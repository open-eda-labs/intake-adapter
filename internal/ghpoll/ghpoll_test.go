package ghpoll

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/normalize"
)

var t0 = time.Date(2026, 12, 26, 16, 0, 0, 0, time.UTC)

const (
	repo   = "open-eda-labs/pay-command-ms"
	first  = "open-eda-labs/pay-command-ms:12345678901:1"
	second = "open-eda-labs/pay-command-ms:12345678902:2"
)

type env struct {
	p       *Poller
	mu      sync.Mutex
	reqs    []*http.Request
	status  int
	body    []byte
	batches [][]string
	answer  func(ids []string) []string
	logs    *bytes.Buffer
	now     time.Time
	killed  bool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	body, err := os.ReadFile("../normalize/testdata/github-runs.json")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{status: http.StatusOK, body: body, logs: &bytes.Buffer{}, now: t0}
	e.answer = func(ids []string) []string {
		out := make([]string, len(ids))
		for i := range out {
			out[i] = "accepted"
		}
		return out
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.reqs = append(e.reqs, r)
		status, body := e.status, e.body
		e.mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	e.p = &Poller{
		API: srv.URL, Token: "t-fake", Repos: []string{repo}, Client: srv.Client(),
		Kill: func() bool { return e.killed },
		Ingest: func(_ context.Context, as []normalize.Alert) []string {
			ids := make([]string, len(as))
			for i, a := range as {
				ids[i] = a.ID
			}
			e.mu.Lock()
			e.batches = append(e.batches, ids)
			e.mu.Unlock()
			return e.answer(ids)
		},
		Now:    func() time.Time { return e.now },
		Logger: slog.New(slog.NewJSONHandler(e.logs, nil)),
	}
	return e
}

func TestOnceIngestsOwnFailures(t *testing.T) {
	e := newEnv(t)
	e.p.Once(context.Background())
	if len(e.batches) != 1 || !slices.Equal(e.batches[0], []string{first, second}) {
		t.Fatalf("lotes = %v", e.batches)
	}
	r := e.reqs[0]
	if r.URL.Path != "/repos/"+repo+"/actions/runs" {
		t.Fatalf("path = %s", r.URL.Path)
	}
	q := r.URL.Query()
	if q.Get("status") != "failure" || q.Get("per_page") != "100" || q.Get("created") != ">=2026-12-26T15:00:00Z" {
		t.Fatalf("query = %v", q)
	}
	if r.Header.Get("Authorization") != "Bearer t-fake" || r.Header.Get("Accept") != "application/vnd.github+json" ||
		r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
		t.Fatalf("headers = %v", r.Header)
	}
	if !strings.Contains(e.logs.String(), `"invalid":1`) {
		t.Fatalf("execução reprovada pelo contrato não foi logada: %s", e.logs)
	}
}

func TestOnceDoesNotIngestTwice(t *testing.T) {
	e := newEnv(t)
	e.p.Once(context.Background())
	e.p.Once(context.Background())
	if len(e.batches) != 1 {
		t.Fatalf("lotes = %v", e.batches)
	}
	if len(e.reqs) != 2 {
		t.Fatalf("consultas = %d", len(e.reqs))
	}
}

func TestOnceRetriesWhatWasNotAcceptedNorDuplicate(t *testing.T) {
	e := newEnv(t)
	e.answer = func([]string) []string { return []string{"error:dispatch", "duplicate"} }
	e.p.Once(context.Background())
	e.answer = func(ids []string) []string { return []string{"throttled"} }
	e.p.Once(context.Background())
	e.answer = func([]string) []string { return nil } // auditoria ou gravação falhou
	e.p.Once(context.Background())
	want := [][]string{{first, second}, {first}, {first}}
	if !slices.EqualFunc(e.batches, want, slices.Equal) {
		t.Fatalf("lotes = %v, quer %v", e.batches, want)
	}
}

func TestSeenIsKeptForTheWholeLookback(t *testing.T) {
	e := newEnv(t)
	e.p.Once(context.Background())
	e.now = t0.Add(Lookback)
	e.p.Once(context.Background())
	if len(e.batches) != 1 {
		t.Fatalf("lotes = %v", e.batches)
	}
}

func TestNoContractWarningWhenEveryRunPasses(t *testing.T) {
	e := newEnv(t)
	e.body = []byte(strings.Replace(string(e.body), "feature/ação", "feature/acao", 1))
	e.p.Once(context.Background())
	if strings.Contains(e.logs.String(), "reprovadas") || len(e.batches[0]) != 3 {
		t.Fatalf("lotes = %v, logs = %s", e.batches, e.logs)
	}
}

func TestSeenIsForgottenAfterLookback(t *testing.T) {
	e := newEnv(t)
	e.p.Once(context.Background())
	e.now = t0.Add(Lookback + time.Second)
	e.p.Once(context.Background())
	// fora da janela a API não devolveria a execução; a gravação devolve, e ela volta a ser enviada
	if len(e.batches) != 2 || len(e.p.seen) != 2 {
		t.Fatalf("lotes = %v, seen = %v", e.batches, e.p.seen)
	}
}

func TestKillSwitchSkipsTheAPI(t *testing.T) {
	e := newEnv(t)
	e.killed = true
	e.p.Once(context.Background())
	if len(e.reqs) != 0 || len(e.batches) != 0 {
		t.Fatalf("consultas = %d, lotes = %v", len(e.reqs), e.batches)
	}
	if !strings.Contains(e.logs.String(), "kill switch") {
		t.Fatalf("logs = %s", e.logs)
	}
}

func TestAPIErrorLogsOnlyTheStatusAndGoesOn(t *testing.T) {
	e := newEnv(t)
	e.p.Repos = []string{repo, "open-eda-labs/pay-spi-sim"}
	e.status, e.body = http.StatusForbidden, []byte(`{"message": "segredo-no-corpo"}`)
	e.p.Once(context.Background())
	if len(e.reqs) != 2 || len(e.batches) != 0 {
		t.Fatalf("consultas = %d, lotes = %v", len(e.reqs), e.batches)
	}
	if strings.Contains(e.logs.String(), "segredo-no-corpo") || strings.Contains(e.logs.String(), "t-fake") || !strings.Contains(e.logs.String(), "403") {
		t.Fatalf("logs = %s", e.logs)
	}
}

func TestUnreadableBodyIsLogged(t *testing.T) {
	e := newEnv(t)
	e.body = []byte(`{"workflow_runs": [`)
	e.p.Once(context.Background())
	if len(e.batches) != 0 || !strings.Contains(e.logs.String(), "lista ilegível") {
		t.Fatalf("lotes = %v, logs = %s", e.batches, e.logs)
	}
}

func TestBodyOverTheLimitIsUnreadable(t *testing.T) {
	e := newEnv(t)
	e.body = append(bytes.Repeat([]byte(" "), maxBody), e.body...)
	e.p.Once(context.Background())
	if len(e.batches) != 0 {
		t.Fatalf("lotes = %v", e.batches)
	}
}

func TestNetworkErrorIsLogged(t *testing.T) {
	e := newEnv(t)
	e.p.API = "http://127.0.0.1:1"
	e.p.Once(context.Background())
	if len(e.batches) != 0 || !strings.Contains(e.logs.String(), "consulta ao GitHub falhou") {
		t.Fatalf("lotes = %v, logs = %s", e.batches, e.logs)
	}
}

func TestRunPollsAtOnceAndUntilCancelled(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.p.Run(ctx, time.Millisecond); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.mu.Lock()
		n := len(e.reqs)
		e.mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("só %d consultas", n)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run não parou")
	}
}
