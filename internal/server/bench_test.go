package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/audit"
	"github.com/open-eda-labs/intake-adapter/internal/dispatch"
	"github.com/open-eda-labs/intake-adapter/internal/limits"
	"github.com/open-eda-labs/intake-adapter/internal/payload"
	"github.com/open-eda-labs/intake-adapter/internal/verify"
)

const benchAlert = `{"status":"firing","labels":{"alertname":"Latência p95 alta","__alert_rule_uid__":"demo-latency-p95","service":"demo-service","environment":"lab","severity":"high","metric":"http_server_requests_seconds","unit":"s","threshold":"0.5"},"annotations":{"summary":"Latência acima do limite","description":"Texto livre do emissor"},"startsAt":"2026-11-14T14:20:00Z","endsAt":"0001-01-01T00:00:00Z","fingerprint":"%016x","values":{"B":1.84}}`

// benchBody monta um lote de n alertas com fingerprints únicos a partir de seq,
// para cada requisição ir até o despacho em vez de cair em duplicate.
func benchBody(seq uint64, n int) []byte {
	var b strings.Builder
	b.WriteString(`{"receiver":"intake-adapter","status":"firing","alerts":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, benchAlert, seq*uint64(n)+uint64(i))
	}
	b.WriteString(`],"version":"1"}`)
	return []byte(b.String())
}

// benchHandler usa auditoria em arquivo de verdade (é o que serializa tudo) e
// limites folgados, para medir o caminho feliz e não o 429.
func benchHandler(b *testing.B) http.Handler {
	b.Helper()
	return benchHandlerWith(b, dispatch.NewFake(0, 1))
}

func benchHandlerWith(b *testing.B, d dispatch.Dispatcher) http.Handler {
	b.Helper()
	now := func() time.Time { return t0 }
	al, err := audit.Open(filepath.Join(b.TempDir(), "audit.jsonl"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = al.Close() })
	return New(Deps{
		Verify:    verify.Config{Secret: secret, RequireTimestamp: true, Window: 5 * time.Minute, Now: now},
		SigHeader: "X-Signature", TsHeader: "X-Timestamp", MaxBody: 1 << 20,
		Instance: "lab", Bucket: "alert-payloads",
		Dispatcher: d, Store: payload.NewMemory(),
		Sem: limits.NewSemaphore(1 << 20), Cap: limits.NewDailyCap(1<<62, now),
		Audit: al, Now: now, Logger: slog.New(slog.DiscardHandler),
	})
}

func benchPost(b *testing.B, h http.Handler, body []byte) {
	ts := strconv.FormatInt(t0.Unix(), 10)
	r := httptest.NewRequest(http.MethodPost, "/v1/grafana", strings.NewReader(string(body)))
	r.Header.Set("X-Timestamp", ts)
	r.Header.Set("X-Signature", sign(ts, body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusAccepted {
		b.Fatalf("status %d", w.Code)
	}
}

// BenchmarkGrafana mede uma entrega de ponta a ponta (HMAC, normalização,
// contrato, auditoria em arquivo, payload, despacho falso) por tamanho de lote.
func BenchmarkGrafana(b *testing.B) {
	for _, n := range []int{1, 10, 100} {
		b.Run(fmt.Sprintf("alerts=%d", n), func(b *testing.B) {
			h := benchHandler(b)
			b.ReportAllocs()
			var seq uint64
			for b.Loop() {
				seq++
				benchPost(b, h, benchBody(seq, n))
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*n), "ns/alert")
		})
	}
}

// BenchmarkGrafanaParallel mede vazão com requisições concorrentes de 1 alerta,
// o formato da rajada do G-P3; o mutex da auditoria é o ponto de contenção.
func BenchmarkGrafanaParallel(b *testing.B) {
	h := benchHandler(b)
	b.ReportAllocs()
	var seq atomic.Uint64
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			benchPost(b, h, benchBody(seq.Add(1), 1))
		}
	})
}

// slowDispatcher imita a latência de rede do Argo, que o Fake não tem.
type slowDispatcher struct {
	dispatch.Dispatcher
	d time.Duration
}

func (s slowDispatcher) Submit(ctx context.Context, name string, p map[string]string) error {
	time.Sleep(s.d)
	return s.Dispatcher.Submit(ctx, name, p)
}

// BenchmarkGrafanaArgoLatency mostra o custo do despacho em série dentro do lote
// quando cada SubmitWorkflow leva 5 ms (estimativa, não medida no cluster).
func BenchmarkGrafanaArgoLatency(b *testing.B) {
	for _, n := range []int{1, 10} {
		b.Run(fmt.Sprintf("alerts=%d", n), func(b *testing.B) {
			h := benchHandlerWith(b, slowDispatcher{dispatch.NewFake(0, 1), 5 * time.Millisecond})
			var seq uint64
			for b.Loop() {
				seq++
				benchPost(b, h, benchBody(seq, n))
			}
		})
	}
}
