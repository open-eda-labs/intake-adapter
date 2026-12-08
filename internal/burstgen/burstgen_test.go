package burstgen

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// N pequeno com dup alto arredondava os corpos únicos para zero e dava pânico.
func TestRunSmallNHighDupDoesNotPanic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	defer srv.Close()
	for _, c := range []Config{
		{N: 1, Dup: 0.5},
		{N: 1, Dup: 0.9},
		{N: 3, Dup: 0.9},
	} {
		c.URL, c.Secret, c.Batch, c.Duration, c.Seed = srv.URL, []byte("s"), 1, 10*time.Millisecond, 1
		res, err := Run(context.Background(), c)
		if err != nil {
			t.Fatalf("N=%d dup=%v: %v", c.N, c.Dup, err)
		}
		if res.Sent < c.N || len(res.IDs) < 1 {
			t.Errorf("N=%d dup=%v: sent=%d ids=%d", c.N, c.Dup, res.Sent, len(res.IDs))
		}
	}
}

// servidor devolve um adapter de mentira: 202 na primeira vez que vê um corpo,
// 200 nas repetições, como o adapter de verdade.
func servidor(t *testing.T, delay time.Duration) (*httptest.Server, func() int) {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]bool{}
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		time.Sleep(delay)
		mu.Lock()
		defer mu.Unlock()
		n++
		if seen[string(b)] {
			w.WriteHeader(http.StatusOK)
			return
		}
		seen[string(b)] = true
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(srv.Close)
	return srv, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

func base(url string) Config {
	return Config{URL: url, Secret: []byte("s"), N: 10, Batch: 1, Duration: time.Millisecond, Seed: 7}
}

func TestRunRejectsInvalidParams(t *testing.T) {
	for nome, mod := range map[string]func(*Config){
		"N zero":         func(c *Config) { c.N = 0 },
		"N negativo":     func(c *Config) { c.N = -1 },
		"batch zero":     func(c *Config) { c.Batch = 0 },
		"batch negativo": func(c *Config) { c.Batch = -1 },
		"duração zero":   func(c *Config) { c.Duration = 0 },
		"duração neg":    func(c *Config) { c.Duration = -time.Second },
		"dup negativo":   func(c *Config) { c.Dup = -0.1 },
		"dup um":         func(c *Config) { c.Dup = 1 },
		"redeliver neg":  func(c *Config) { c.Redeliver = -0.1 },
		"redeliver > 1":  func(c *Config) { c.Redeliver = 1.1 },
	} {
		c := base("http://127.0.0.1:1")
		mod(&c)
		if _, err := Run(context.Background(), c); err == nil {
			t.Errorf("%s: aceitou parâmetros inválidos", nome)
		}
	}
}

func TestRunAcceptsBoundaryParams(t *testing.T) {
	srv, _ := servidor(t, 0)
	for nome, mod := range map[string]func(*Config){
		"N um":          func(c *Config) { c.N = 1 },
		"batch um":      func(c *Config) { c.Batch = 1 },
		"duração 1ns":   func(c *Config) { c.Duration = 1 },
		"dup zero":      func(c *Config) { c.Dup = 0 },
		"dup 0,99":      func(c *Config) { c.Dup = 0.99 },
		"dup 0,5":       func(c *Config) { c.Dup = 0.5 },
		"redeliver 0":   func(c *Config) { c.Redeliver = 0 },
		"redeliver 1":   func(c *Config) { c.Redeliver = 1 },
		"redeliver 0,5": func(c *Config) { c.Redeliver = 0.5 },
	} {
		c := base(srv.URL)
		mod(&c)
		if _, err := Run(context.Background(), c); err != nil {
			t.Errorf("%s: %v", nome, err)
		}
	}
}

func TestRunCounts(t *testing.T) {
	srv, hits := servidor(t, 0)
	c := base(srv.URL)
	c.N, c.Dup, c.Redeliver, c.Batch = 20, 0.25, 0.25, 2
	res, err := Run(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	// 20 entregas, 25% duplicatas: 15 corpos únicos de 2 alertas; 5 reentregas
	if res.Sent != 25 || hits() != 25 {
		t.Errorf("sent=%d hits=%d, quer 25", res.Sent, hits())
	}
	if res.Accepted != 15 || res.Duplicate != 10 || res.Failed != 0 {
		t.Errorf("accepted=%d duplicate=%d failed=%d, quer 15/10/0", res.Accepted, res.Duplicate, res.Failed)
	}
	if len(res.IDs) != 30 || len(res.Acked) != 30 {
		t.Errorf("ids=%d acked=%d, quer 30", len(res.IDs), len(res.Acked))
	}
	for _, id := range res.IDs {
		if !res.Acked[id] {
			t.Errorf("%s sem ack", id)
		}
	}
	if res.Lost != nil || res.DuplicateWorkflows != nil {
		t.Error("Lost e DuplicateWorkflows têm de ficar nil")
	}
}

func TestRunNoRedeliverWhenZero(t *testing.T) {
	srv, hits := servidor(t, 0)
	c := base(srv.URL)
	c.N = 12
	res, _ := Run(context.Background(), c)
	if res.Sent != 12 || hits() != 12 || res.Accepted != 12 {
		t.Errorf("sent=%d hits=%d accepted=%d", res.Sent, hits(), res.Accepted)
	}
}

func TestRunStatusClasses(t *testing.T) {
	for code, c := range map[int]struct {
		failed, duplicate, accepted int
		acked                       bool
	}{
		http.StatusOK:           {0, 5, 0, true},
		http.StatusAccepted:     {0, 0, 5, true},
		http.StatusNoContent:    {5, 0, 0, true}, // 2xx que o adapter não usa conta como falha, mas é ack
		http.StatusBadRequest:   {5, 0, 0, false},
		http.StatusUnauthorized: {5, 0, 0, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		cfg := base(srv.URL)
		cfg.N = 5
		res, err := Run(context.Background(), cfg)
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if res.Failed != c.failed || res.Duplicate != c.duplicate || res.Accepted != c.accepted || (len(res.Acked) > 0) != c.acked {
			t.Errorf("HTTP %d: failed=%d duplicate=%d accepted=%d acked=%d", code, res.Failed, res.Duplicate, res.Accepted, len(res.Acked))
		}
	}
}

func TestRunP95OfOneDelivery(t *testing.T) {
	srv, _ := servidor(t, 3*time.Millisecond)
	c := base(srv.URL)
	c.N = 1
	res, err := Run(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.P95ms < 3 {
		t.Errorf("P95ms = %v, quer >= 3", res.P95ms)
	}
}

func TestRunCancelledBeforeStart(t *testing.T) {
	srv, hits := servidor(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := Run(ctx, base(srv.URL))
	if !errors.Is(err, context.Canceled) || res.Sent != 0 || res.P95ms != 0 || hits() != 0 {
		t.Errorf("err=%v sent=%d p95=%v hits=%d", err, res.Sent, res.P95ms, hits())
	}
}

func TestRunBadURLFailsEverything(t *testing.T) {
	c := base(":sem-esquema")
	c.N = 3
	res, err := Run(context.Background(), c)
	if err != nil || res.Sent != 3 || res.Failed != 3 || res.P95ms != 0 || len(res.Acked) != 0 {
		t.Errorf("err=%v res=%+v", err, res)
	}
}

func TestRunIsDeterministicPerSeed(t *testing.T) {
	srv, _ := servidor(t, 0)
	c := base(srv.URL)
	c.N, c.Dup = 10, 0.2
	a, _ := Run(context.Background(), c)
	b, _ := Run(context.Background(), c)
	if !slices.Equal(a.IDs, b.IDs) {
		t.Errorf("mesma semente, ids diferentes: %v vs %v", a.IDs, b.IDs)
	}
	c.Seed++
	d, _ := Run(context.Background(), c)
	if slices.Equal(a.IDs, d.IDs) {
		t.Error("semente diferente repetiu os ids")
	}
	// N-dup corpos únicos: 10 - round(10*0,2) = 8
	if len(a.IDs) != 8 {
		t.Errorf("ids = %d, quer 8", len(a.IDs))
	}
}

func TestDefaultClient(t *testing.T) {
	cl := defaultClient()
	tr, ok := cl.Transport.(*http.Transport)
	if !ok || tr.MaxIdleConnsPerHost != 64 || cl.Timeout != 10*time.Second {
		t.Errorf("cliente = %+v", cl)
	}
}

func TestP95ms(t *testing.T) {
	ms := func(n ...int) []time.Duration {
		out := make([]time.Duration, len(n))
		for i, v := range n {
			out[i] = time.Duration(v) * time.Millisecond
		}
		return out
	}
	seq := func(n int) []time.Duration { // n..1 em ordem decrescente: força a ordenação
		out := make([]time.Duration, n)
		for i := range out {
			out[i] = time.Duration(n-i) * time.Millisecond
		}
		return out
	}
	for nome, c := range map[string]struct {
		in   []time.Duration
		want float64
	}{
		"vazio":      {nil, 0},
		"um":         {ms(5), 5},
		"dois":       {ms(9, 1), 9},
		"vinte":      {seq(20), 19},
		"vinte e um": {seq(21), 20},
		"cem":        {seq(100), 95},
		"fração":     {[]time.Duration{1500 * time.Microsecond}, 1.5},
	} {
		in := slices.Clone(c.in)
		if got := p95ms(c.in); got != c.want {
			t.Errorf("%s: %v, quer %v", nome, got, c.want)
		}
		if !slices.Equal(in, c.in) {
			t.Errorf("%s: p95ms alterou a entrada", nome)
		}
	}
}

// deliverCom roda deliver contra um servidor que responde a sequência dada
// (um código por tentativa; 0 derruba a conexão) e devolve o que viu.
func deliverCom(t *testing.T, ctx context.Context, seq ...int) (code int, lats int, waits []time.Duration, hits int) {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		i := hits
		hits++
		mu.Unlock()
		c := seq[min(i, len(seq)-1)]
		if c == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(c)
	}))
	defer srv.Close()
	cfg := Config{URL: srv.URL, Secret: []byte("s"), Client: srv.Client(), pause: func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return true
	}}
	code, l := cfg.deliver(ctx, []byte("{}"))
	return code, len(l), waits, hits
}

func TestDeliverRetries(t *testing.T) {
	ms := time.Millisecond
	for nome, c := range map[string]struct {
		seq   []int
		code  int
		hits  int
		waits []time.Duration
	}{
		"202 direto":        {[]int{202}, 202, 1, nil},
		"200 direto":        {[]int{200}, 200, 1, nil},
		"400 não repete":    {[]int{400}, 400, 1, nil},
		"499 não repete":    {[]int{499}, 499, 1, nil},
		"429 repete":        {[]int{429, 202}, 202, 2, []time.Duration{50 * ms}},
		"500 repete":        {[]int{500, 503, 200}, 200, 3, []time.Duration{50 * ms, 100 * ms}},
		"rede repete":       {[]int{0, 202}, 202, 2, []time.Duration{50 * ms}},
		"sempre 500":        {[]int{500}, 500, 5, []time.Duration{50 * ms, 100 * ms, 200 * ms, 400 * ms}},
		"sempre rede":       {[]int{0}, 0, 5, []time.Duration{50 * ms, 100 * ms, 200 * ms, 400 * ms}},
		"rede e depois 500": {[]int{500, 0}, 0, 5, []time.Duration{50 * ms, 100 * ms, 200 * ms, 400 * ms}},
	} {
		code, lats, waits, hits := deliverCom(t, context.Background(), c.seq...)
		if code != c.code || hits != c.hits || lats != c.hits || !slices.Equal(waits, c.waits) {
			t.Errorf("%s: code=%d hits=%d lats=%d waits=%v", nome, code, hits, lats, waits)
		}
	}
}

func TestDeliverStopsWhenWaitFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	cfg := Config{URL: srv.URL, Secret: []byte("s"), Client: srv.Client(), pause: func(context.Context, time.Duration) bool { return false }}
	code, lats := cfg.deliver(context.Background(), []byte("{}"))
	if code != 500 || len(lats) != 1 {
		t.Errorf("code=%d lats=%d, quer 500 e 1 tentativa", code, len(lats))
	}
}

func TestDeliverCancelledContextReturnsZero(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, lats, _, hits := deliverCom(t, ctx, 202)
	if code != 0 || hits != 0 || lats != 5 {
		// cada tentativa falha no cliente (contexto cancelado) e é registrada; nenhuma chega ao servidor
		t.Errorf("code=%d hits=%d lats=%d", code, hits, lats)
	}
}

func TestDeliverBadURL(t *testing.T) {
	code, lats := Config{URL: ":sem-esquema"}.deliver(context.Background(), nil)
	if code != 0 || len(lats) != 0 {
		t.Errorf("code=%d lats=%d", code, len(lats))
	}
}

func TestDeliverSignsAndStamps(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
	defer srv.Close()
	body := []byte(`{"a":1}`)
	Config{URL: srv.URL, Secret: []byte("segredo"), Client: srv.Client()}.deliver(context.Background(), body)
	ts := got.Get(TsHeader)
	if ts == "" || got.Get(SigHeader) != Sign([]byte("segredo"), ts, body) || got.Get("Content-Type") != "application/json" {
		t.Errorf("cabeçalhos = %v", got)
	}
}

func TestSleep(t *testing.T) {
	live := context.Background()
	dead, cancel := context.WithCancel(live)
	cancel()
	if !sleep(live, 0) || !sleep(live, -time.Second) || !sleep(live, time.Millisecond) {
		t.Error("sleep com contexto vivo devia voltar true")
	}
	for range 50 { // com os dois canais prontos o select sorteia: 50 voltas deixam o acaso de fora
		if sleep(dead, 0) || sleep(dead, time.Nanosecond) || sleep(dead, time.Hour) {
			t.Fatal("sleep com contexto morto devia voltar false")
		}
	}
	ctx, stop := context.WithTimeout(live, 5*time.Millisecond)
	defer stop()
	if sleep(ctx, time.Hour) {
		t.Error("contexto que acaba no meio da espera devia dar false")
	}
}

func TestWaitUsesPauseWhenSet(t *testing.T) {
	var got time.Duration
	c := Config{pause: func(_ context.Context, d time.Duration) bool { got = d; return false }}
	if c.wait(context.Background(), time.Hour) || got != time.Hour {
		t.Errorf("wait não usou pause: got=%v", got)
	}
	if !(Config{}).wait(context.Background(), 0) {
		t.Error("sem pause, wait deve dormir de verdade")
	}
}
