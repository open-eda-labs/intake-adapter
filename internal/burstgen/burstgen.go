// Package burstgen gera a rajada do ADR-0009 contra o adapter: eventos
// sintéticos assinados, duplicatas exatas, reentrega e retry como o Grafana.
package burstgen

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Mesmos padrões do cmd/intake-adapter (INTAKE_SIG_HEADER, INTAKE_TS_HEADER).
const (
	SigHeader = "X-Grafana-Alerting-Signature"
	TsHeader  = "X-Grafana-Alerting-Timestamp"
)

const (
	maxAttempts = 5
	backoff     = 50 * time.Millisecond
)

type Config struct {
	URL      string
	Secret   []byte
	N        int // entregas agendadas; com Batch 1, um evento por POST
	Batch    int // alertas por POST
	Duration time.Duration
	Dup      float64 // fração das N entregas que repete um corpo já agendado
	// fração de N reenviada logo depois da primeira resposta do mesmo corpo
	Redeliver float64
	Seed      int64
	Client    *http.Client

	// pause substitui sleep nas esperas entre tentativas; só os testes o definem.
	pause func(ctx context.Context, d time.Duration) bool
}

// Result é o que o cliente vê. Lost e DuplicateWorkflows exigem a auditoria e
// os Workflows do lado do servidor: Run os deixa nil.
type Result struct {
	Sent               int     `json:"sent"`
	Accepted           int     `json:"accepted"`
	Duplicate          int     `json:"duplicate"`
	Failed             int     `json:"failed"`
	Lost               *int    `json:"lost"`
	DuplicateWorkflows *int    `json:"duplicate_workflows"`
	P95ms              float64 `json:"p95_ms"`
	Note               string  `json:"note,omitempty"`

	IDs   []string        `json:"-"` // ids distintos enviados
	Acked map[string]bool `json:"-"` // id que recebeu 2xx ao menos uma vez
}

// Sign assina como verify.Check confere: HMAC-SHA256 hex de "<ts>:<corpo>".
func Sign(secret []byte, ts string, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts + ":"))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

type alert struct {
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	StartsAt    string            `json:"startsAt"`
	EndsAt      string            `json:"endsAt"`
	Fingerprint string            `json:"fingerprint"`
}

// defaultClient guarda conexões ociosas para a rajada e limita cada tentativa a 10 s.
func defaultClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = 64
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

// Run dispara a rajada e devolve o que o cliente viu; o erro é o do contexto
// (cancelamento no meio) ou dos parâmetros.
func Run(ctx context.Context, c Config) (Result, error) {
	if err := c.validate(); err != nil {
		return Result{}, err
	}
	if c.Client == nil {
		c.Client = defaultClient()
	}
	res, lats := c.execute(ctx, newPlan(c, rand.New(rand.NewSource(c.Seed))))
	res.P95ms = p95ms(lats)
	return res, ctx.Err()
}

func (c Config) validate() error {
	if c.N <= 0 || c.Batch <= 0 || c.Duration <= 0 || c.Dup < 0 || c.Dup >= 1 || c.Redeliver < 0 || c.Redeliver > 1 {
		return fmt.Errorf("burstgen: parâmetros inválidos (n=%d batch=%d duration=%s dup=%v redeliver=%v)", c.N, c.Batch, c.Duration, c.Dup, c.Redeliver)
	}
	return nil
}

// plan é a rajada decidida de antemão: os corpos únicos, os ids de cada um, a
// ordem das N entregas e as reentregas extras por posição.
type plan struct {
	bodies [][]byte
	ids    [][]string
	seq    []int       // corpo (índice em bodies) de cada posição
	extra  map[int]int // entregas a mais por posição
}

// newPlan consome rnd nesta ordem: tag, duplicatas, embaralhamento, reentregas.
func newPlan(c Config, rnd *rand.Rand) plan {
	// tag da rodada no fingerprint: rodadas repetidas contra o mesmo cluster não colidem
	tag := fmt.Sprintf("%08x", rnd.Uint32())
	start := time.Now().UTC().Truncate(time.Second)
	// ao menos um corpo único: N=1 com dup=0.5 arredondaria para zero e rnd.Intn(0) entra em pânico
	uniq := max(1, c.N-int(math.Round(float64(c.N)*c.Dup)))
	p := plan{bodies: make([][]byte, uniq), ids: make([][]string, uniq)}
	for u := range uniq {
		p.bodies[u], p.ids[u] = synthetic(c.Batch, tag, start, u)
	}
	p.seq = shuffledSeq(c.N, uniq, rnd)
	p.extra = redeliveries(p.seq, uniq, int(math.Round(float64(c.N)*c.Redeliver)), rnd)
	return p
}

// synthetic monta o corpo único u, com batch alertas, e os ids que o adapter vai derivar dele.
func synthetic(batch int, tag string, start time.Time, u int) ([]byte, []string) {
	starts := start.Format(time.RFC3339)
	as := make([]alert, batch)
	ids := make([]string, batch)
	for k := range as {
		fp := fmt.Sprintf("%s%05x%03x", tag, u, k)
		as[k] = alert{
			Status: "firing", StartsAt: starts, EndsAt: "0001-01-01T00:00:00Z", Fingerprint: fp,
			Labels: map[string]string{
				"alertname": "Rajada sintética", "rule_id": "burst-synthetic",
				"service": "demo-service", "environment": "lab", "severity": "info",
			},
		}
		// mesmo formato de id do normalize: <fingerprint>:<startsAt compacto>:<status>
		ids[k] = fp + ":" + start.Format("20060102T150405Z") + ":firing"
	}
	body, _ := json.Marshal(map[string]any{"receiver": "intake-adapter", "status": "firing", "alerts": as})
	return body, ids
}

// shuffledSeq dá a ordem das n entregas: cada um dos uniq corpos ao menos uma
// vez, o resto sorteado como duplicata exata, tudo embaralhado.
func shuffledSeq(n, uniq int, rnd *rand.Rand) []int {
	seq := make([]int, n)
	for i := range seq {
		seq[i] = i
		if i >= uniq {
			seq[i] = rnd.Intn(uniq)
		}
	}
	rnd.Shuffle(len(seq), func(i, j int) { seq[i], seq[j] = seq[j], seq[i] })
	return seq
}

// redeliveries sorteia até count corpos para reenviar na primeira posição em que aparecem.
func redeliveries(seq []int, uniq, count int, rnd *rand.Rand) map[int]int {
	extra := map[int]int{}
	for _, u := range rnd.Perm(uniq)[:min(uniq, count)] {
		extra[slices.Index(seq, u)] = 1
	}
	return extra
}

// count soma uma resposta ao resultado: 202 é aceito, 200 duplicata, o resto
// falha; qualquer 2xx confirma os ids do corpo. Quem chama segura o mutex.
func (r *Result) count(code int, ids []string) {
	r.Sent++
	switch {
	case code == http.StatusAccepted:
		r.Accepted++
	case code == http.StatusOK:
		r.Duplicate++
	default:
		r.Failed++
	}
	if code/100 == 2 {
		for _, id := range ids {
			r.Acked[id] = true
		}
	}
}

// execute agenda as entregas do plano ao longo de Duration e espera todas.
func (c Config) execute(ctx context.Context, p plan) (Result, []time.Duration) {
	var (
		mu   sync.Mutex
		lats []time.Duration
		wg   sync.WaitGroup
	)
	res := Result{Acked: map[string]bool{}, IDs: slices.Concat(p.ids...)}
	t0 := time.Now()
	for i, u := range p.seq {
		wg.Go(func() {
			if !sleep(ctx, time.Until(t0.Add(c.Duration*time.Duration(i)/time.Duration(c.N)))) {
				return
			}
			for range 1 + p.extra[i] {
				code, l := c.deliver(ctx, p.bodies[u])
				mu.Lock()
				lats = append(lats, l...)
				res.count(code, p.ids[u])
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return res, lats
}

// p95ms é o percentil 95 por posto mais próximo, em milissegundos; 0 sem amostras.
func p95ms(lats []time.Duration) float64 {
	if len(lats) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(lats))
	return float64(s[int(math.Ceil(0.95*float64(len(s))))-1].Microseconds()) / 1000
}

// deliver repete em 429, 5xx e erro de rede, como o Grafana, e devolve o último
// status (0 se nem houve resposta) e a latência de cada tentativa.
func (c Config) deliver(ctx context.Context, body []byte) (int, []time.Duration) {
	var lats []time.Duration
	var code int
	for a := range maxAttempts {
		if a > 0 && !c.wait(ctx, backoff<<(a-1)) {
			break
		}
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
		if err != nil {
			return 0, lats
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(TsHeader, ts)
		r.Header.Set(SigHeader, Sign(c.Secret, ts, body))
		t := time.Now()
		resp, err := c.Client.Do(r)
		code = 0
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			code = resp.StatusCode
		}
		lats = append(lats, time.Since(t))
		if err == nil && code != http.StatusTooManyRequests && code < 500 {
			break
		}
	}
	return code, lats
}

func (c Config) wait(ctx context.Context, d time.Duration) bool {
	if c.pause != nil {
		return c.pause(ctx, d)
	}
	return sleep(ctx, d)
}

// sleep dorme d e diz se pôde: false se o contexto já acabou ou acabou no meio.
func sleep(ctx context.Context, d time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
