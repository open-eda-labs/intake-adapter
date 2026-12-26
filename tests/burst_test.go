// Pacote tests roda o servidor real em processo contra os critérios do ADR-0009
// (rajada) e o gate D-44 (injeção e canários).
package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/audit"
	"github.com/open-eda-labs/intake-adapter/internal/burstgen"
	"github.com/open-eda-labs/intake-adapter/internal/dispatch"
	"github.com/open-eda-labs/intake-adapter/internal/limits"
	"github.com/open-eda-labs/intake-adapter/internal/payload"
	"github.com/open-eda-labs/intake-adapter/internal/server"
	"github.com/open-eda-labs/intake-adapter/internal/verify"
)

const source = "/grafana/lab"

var secret = []byte("segredo-de-teste")

// burstWindow comprime os 10 s do ADR-0009 para o teste não demorar; os mesmos
// 500 eventos em 1 s são 10x a taxa, o que só endurece o p95.
const burstWindow = time.Second

type env struct {
	srv         *httptest.Server
	fake        *dispatch.Fake
	audit, logs *bytes.Buffer
}

func newEnv(t *testing.T, failRate float64) *env {
	t.Helper()
	e := &env{fake: dispatch.NewFake(failRate, 7), audit: &bytes.Buffer{}, logs: &bytes.Buffer{}}
	h := server.New(server.Deps{
		Verify:    verify.Config{Secret: secret, RequireTimestamp: true, Window: 5 * time.Minute},
		SigHeader: burstgen.SigHeader, TsHeader: burstgen.TsHeader, MaxBody: 256 << 10,
		Instance: "lab", Bucket: "alert-payloads",
		Dispatcher: e.fake, Store: payload.NewMemory(),
		Sem: limits.NewSemaphore(16), Cap: limits.NewDailyCap(100000, time.Now),
		Audit: audit.New(e.audit), Logger: slog.New(slog.NewJSONHandler(e.logs, nil)),
	})
	e.srv = httptest.NewServer(h)
	t.Cleanup(e.srv.Close)
	return e
}

type auditLine struct {
	EventID  string `json:"event_id"`
	Decision string `json:"decision"`
}

func auditLines(t *testing.T, b []byte) []auditLine {
	t.Helper()
	var out []auditLine
	for _, s := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var l auditLine
		if err := json.Unmarshal([]byte(s), &l); err != nil {
			t.Fatalf("linha de auditoria ilegível: %v", err)
		}
		out = append(out, l)
	}
	return out
}

func TestBurstADR0009(t *testing.T) {
	e := newEnv(t, 0.05)
	res, err := burstgen.Run(context.Background(), burstgen.Config{
		URL: e.srv.URL + "/v1/grafana", Secret: secret,
		N: 500, Duration: burstWindow, Dup: 0.20, Redeliver: 0.05, Batch: 1, Seed: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.srv.Close() // espera os handlers terminarem antes de ler a auditoria

	if err := audit.Verify(bytes.NewReader(e.audit.Bytes())); err != nil {
		t.Fatalf("cadeia de auditoria: %v", err)
	}
	received := map[string]bool{}
	count := map[string]int{}
	for _, l := range auditLines(t, e.audit.Bytes()) {
		count[l.Decision]++
		if l.Decision == "received" {
			received[l.EventID] = true
		}
	}
	names := map[string]bool{}
	for _, n := range e.fake.Names() {
		names[n] = true
	}

	lost := 0
	for _, id := range res.IDs {
		if !received[id] || (res.Acked[id] && !names[dispatch.Name("triage", source, id)]) {
			lost++
		}
		if !received[id] {
			t.Errorf("id %s sem linha received", id)
		}
		if !names[dispatch.Name("triage", source, id)] {
			t.Errorf("id %s sem Workflow", id)
		}
	}
	dupWF := max(0, len(e.fake.Names())-len(res.IDs))
	res.Lost, res.DuplicateWorkflows = &lost, &dupWF
	report, _ := json.Marshal(res)
	t.Logf("rajada: %s; decisões: %v", report, count)

	if res.Sent != 525 || len(res.IDs) != 400 {
		t.Errorf("sent = %d, ids = %d; quer 525 e 400", res.Sent, len(res.IDs))
	}
	if lost != 0 || dupWF != 0 || res.Failed != 0 {
		t.Errorf("lost = %d, duplicate_workflows = %d, failed = %d; quer 0", lost, dupWF, res.Failed)
	}
	if res.P95ms >= 2000 {
		t.Errorf("p95 = %.1f ms, quer < 2000", res.P95ms)
	}
	// sem falha injetada nem duplicata o teste não provaria nada
	if count["error:dispatch"] == 0 || count["duplicate"] == 0 {
		t.Errorf("rajada sem falha ou sem duplicata: %v", count)
	}
}
