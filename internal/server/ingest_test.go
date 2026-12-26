package server

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/audit"
	"github.com/open-eda-labs/intake-adapter/internal/dispatch"
	"github.com/open-eda-labs/intake-adapter/internal/normalize"
	"github.com/open-eda-labs/intake-adapter/internal/payload"
)

const ciSource = "/github/open-eda-labs"

// ciAlerts monta eventos `ci.failed` pelo normalizador, como o poller faz.
func ciAlerts(t *testing.T, ids ...int) []normalize.Alert {
	t.Helper()
	var runs []string
	for _, id := range ids {
		runs = append(runs, `{"id": `+strconv.Itoa(10+id)+`, "run_attempt": 1, "path": ".github/workflows/ci.yml", "conclusion": "failure",
			"head_sha": "6e57a21c0ffee0ddba11c0ffee0ddba11c0ffee0", "head_branch": "main", "run_started_at": "2026-12-26T15:58:40Z",
			"repository": {"full_name": "open-eda-labs/pay-command-ms"}, "head_repository": {"full_name": "open-eda-labs/pay-command-ms"}}`)
	}
	as, invalid, err := normalize.FromGitHubRuns([]byte(`{"workflow_runs": [`+strings.Join(runs, ",")+`]}`), normalize.Options{
		Now: func() time.Time { return t0 }, Traceparent: normalize.NewTraceparent,
	})
	if err != nil || invalid != 0 || len(as) != len(ids) {
		t.Fatalf("as=%d invalid=%d err=%v", len(as), invalid, err)
	}
	return as
}

func TestIngestUsesTheRouteAndStoresOnlyTheEvent(t *testing.T) {
	e := newEnv(t, nil)
	ci := dispatch.NewFake(0, 1)
	as := ciAlerts(t, 7)
	got := e.h.(*Server).Ingest(context.Background(), as, Route{Dispatcher: ci, Prefix: "ci-fix"})
	if !slices.Equal(got, []string{"accepted"}) {
		t.Fatalf("decisões = %v", got)
	}
	name := dispatch.Name("ci-fix", ciSource, as[0].ID)
	if n := ci.Names(); !slices.Equal(n, []string{name}) {
		t.Fatalf("ci-fix = %v, quer %v", n, name)
	}
	if n := e.fake.Names(); len(n) != 0 {
		t.Fatalf("o despachante da triagem recebeu %v", n)
	}
	p := ci.Params(name)
	if p["event-id"] != as[0].ID || p["dataref"] != "https://api.github.com/repos/open-eda-labs/pay-command-ms/actions/runs/17" ||
		p["event-ref"] != payload.DataRef("alert-payloads", payload.EventKey(as[0].ID)) || !tpRe.MatchString(p["traceparent"]) {
		t.Fatalf("params = %v", p)
	}
	if doc, ok := e.mem.Get(payload.EventKey(as[0].ID)); !ok || !bytes.Equal(doc, as[0].Doc) {
		t.Fatal("evento não gravado antes do despacho")
	}
	lines := auditDecisions(t, e)
	if !slices.Equal(lines, []string{"received", "accepted"}) {
		t.Fatalf("auditoria = %v", lines)
	}
	if got := e.h.(*Server).Ingest(context.Background(), as, Route{Dispatcher: ci, Prefix: "ci-fix"}); !slices.Equal(got, []string{"duplicate"}) {
		t.Fatalf("segunda vez = %v", got)
	}
}

func TestIngestStoreFailureDispatchesNothing(t *testing.T) {
	e := newEnv(t, nil)
	ci := dispatch.NewFake(0, 1)
	e.mem.FailNext(1)
	if got := e.h.(*Server).Ingest(context.Background(), ciAlerts(t, 7, 8), Route{Dispatcher: ci, Prefix: "ci-fix"}); got != nil {
		t.Fatalf("decisões = %v", got)
	}
	if len(ci.Names()) != 0 {
		t.Fatal("despachou sem evento gravado")
	}
	if lines := auditDecisions(t, e); !slices.Equal(lines, []string{"received", "received", "error:store", "error:store"}) {
		t.Fatalf("auditoria = %v", lines)
	}
}

func TestIngestAuditFailureDispatchesNothing(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Audit = audit.New(&flaky{failAt: 1}) })
	ci := dispatch.NewFake(0, 1)
	if got := e.h.(*Server).Ingest(context.Background(), ciAlerts(t, 7), Route{Dispatcher: ci, Prefix: "ci-fix"}); got != nil {
		t.Fatalf("decisões = %v", got)
	}
	if len(ci.Names()) != 0 {
		t.Fatal("despachou sem auditoria")
	}
}

func TestIngestEmptyIsNoop(t *testing.T) {
	e := newEnv(t, nil)
	if got := e.h.(*Server).Ingest(context.Background(), nil, Route{Dispatcher: dispatch.NewFake(0, 1), Prefix: "ci-fix"}); len(got) != 0 {
		t.Fatalf("decisões = %v", got)
	}
	if e.audit.Len() != 0 {
		t.Fatal("lote vazio auditou")
	}
}

func auditDecisions(t *testing.T, e *env) []string {
	t.Helper()
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(e.audit.String()), "\n") {
		var m struct {
			Decision string `json:"decision"`
		}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m.Decision)
	}
	return out
}
