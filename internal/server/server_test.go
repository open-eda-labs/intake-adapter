package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/audit"
	"github.com/open-eda-labs/intake-adapter/internal/dispatch"
	"github.com/open-eda-labs/intake-adapter/internal/limits"
	"github.com/open-eda-labs/intake-adapter/internal/payload"
	"github.com/open-eda-labs/intake-adapter/internal/verify"
)

var (
	t0     = time.Date(2026, 11, 14, 14, 20, 5, 0, time.UTC)
	secret = []byte("segredo-de-teste")
	tpRe   = regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`)
)

const source = "/grafana/lab"

type env struct {
	h     http.Handler
	fake  *dispatch.Fake
	mem   *payload.Memory
	audit *bytes.Buffer
	logs  *bytes.Buffer
}

func newEnv(t *testing.T, mod func(*Deps)) *env {
	t.Helper()
	now := func() time.Time { return t0 }
	e := &env{fake: dispatch.NewFake(0, 1), mem: payload.NewMemory(), audit: &bytes.Buffer{}, logs: &bytes.Buffer{}}
	d := Deps{
		Verify:    verify.Config{Secret: secret, RequireTimestamp: true, Window: 5 * time.Minute, Now: now},
		SigHeader: "X-Signature", TsHeader: "X-Timestamp", MaxBody: 256 << 10,
		Instance: "lab", Bucket: "alert-payloads",
		Dispatcher: e.fake, Store: e.mem,
		Sem: limits.NewSemaphore(16), Cap: limits.NewDailyCap(5000, now),
		Kill: func() bool { return false }, Audit: audit.New(e.audit), Now: now,
		Logger: slog.New(slog.NewJSONHandler(e.logs, nil)),
	}
	if mod != nil {
		mod(&d)
	}
	e.h = New(d)
	return e
}

func sign(ts string, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(ts + ":"))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func (e *env) postRaw(body []byte, ts, sig string) int {
	r := httptest.NewRequest(http.MethodPost, "/v1/grafana", bytes.NewReader(body))
	if ts != "" {
		r.Header.Set("X-Timestamp", ts)
	}
	if sig != "" {
		r.Header.Set("X-Signature", sig)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w.Code
}

func (e *env) post(body []byte) int {
	ts := strconv.FormatInt(t0.Unix(), 10)
	return e.postRaw(body, ts, sign(ts, body))
}

type auditLine struct {
	TraceID    string `json:"trace_id"`
	EventID    string `json:"event_id"`
	Decision   string `json:"decision"`
	Workflow   string `json:"workflow"`
	BodySHA256 string `json:"body_sha256"`
}

func lines(t *testing.T, b []byte) []auditLine {
	t.Helper()
	var out []auditLine
	for _, s := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if s == "" {
			continue
		}
		var l auditLine
		if err := json.Unmarshal([]byte(s), &l); err != nil {
			t.Fatalf("linha de auditoria ilegível: %v", err)
		}
		out = append(out, l)
	}
	return out
}

func decisions(t *testing.T, b []byte) []string {
	var out []string
	for _, l := range lines(t, b) {
		out = append(out, l.Decision)
	}
	return out
}

func (e *env) want(t *testing.T, got, code int, dec ...string) {
	t.Helper()
	if got != code {
		t.Errorf("status = %d, quer %d", got, code)
	}
	if d := decisions(t, e.audit.Bytes()); !slices.Equal(d, dec) {
		t.Errorf("decisões = %v, quer %v", d, dec)
	}
	if err := audit.Verify(bytes.NewReader(e.audit.Bytes())); err != nil {
		t.Errorf("cadeia: %v", err)
	}
}

func fixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/grafana-firing.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// batch monta um lote com uma cópia do alerta da fixture por fingerprint.
func batch(t *testing.T, fps ...string) []byte {
	t.Helper()
	var w map[string]any
	if err := json.Unmarshal(fixture(t), &w); err != nil {
		t.Fatal(err)
	}
	base := w["alerts"].([]any)[0].(map[string]any)
	var as []any
	for _, fp := range fps {
		a := map[string]any{}
		for k, v := range base {
			a[k] = v
		}
		a["fingerprint"] = fp
		as = append(as, a)
	}
	w["alerts"] = as
	b, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func id(fp string) string { return fp + ":20261114T142000Z:firing" }

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestHealthz(t *testing.T) {
	e := newEnv(t, nil)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("healthz = %d", w.Code)
	}
}

func TestKillSwitch(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Kill = func() bool { return true } })
	body := fixture(t)
	e.want(t, e.post(body), 200, "dropped:kill_switch")
	if l := lines(t, e.audit.Bytes())[0]; l.BodySHA256 != shaHex(body) || l.EventID != "" {
		t.Errorf("linha = %+v", l)
	}
	if len(e.fake.Names()) != 0 {
		t.Error("kill switch despachou")
	}
}

func TestTooLarge(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.MaxBody = 100 })
	e.want(t, e.post(fixture(t)), 413, "rejected:size")
}

func TestAuth(t *testing.T) {
	body := fixture(t)
	ts := strconv.FormatInt(t0.Unix(), 10)
	old := strconv.FormatInt(t0.Add(-10*time.Minute).Unix(), 10)
	cases := map[string]struct{ ts, sig string }{
		"assinatura errada": {ts, sign(ts, []byte("outro corpo"))},
		"obsoleta":          {old, sign(old, body)},
		"sem assinatura":    {ts, ""},
		"sem timestamp":     {"", sign(ts, body)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.want(t, e.postRaw(body, c.ts, c.sig), 401, "rejected:auth")
			if l := lines(t, e.audit.Bytes())[0]; l.BodySHA256 != shaHex(body) {
				t.Errorf("body_sha256 = %q", l.BodySHA256)
			}
		})
	}
}

func TestNewThenDuplicate(t *testing.T) {
	e := newEnv(t, nil)
	body := fixture(t)
	e.want(t, e.post(body), 202, "received", "accepted")

	name := dispatch.Name("triage", source, id("a1b2c3d4e5f60718"))
	if n := e.fake.Names(); !slices.Equal(n, []string{name}) {
		t.Fatalf("workflows = %v, quer [%s]", n, name)
	}
	key := payload.Key(t0, body)
	p := e.fake.Params(name)
	evRef := payload.DataRef("alert-payloads", payload.EventKey(id("a1b2c3d4e5f60718")))
	if len(p) != 4 || p["event-ref"] != evRef || p["event-id"] != id("a1b2c3d4e5f60718") ||
		p["dataref"] != payload.DataRef("alert-payloads", key) || !tpRe.MatchString(p["traceparent"]) {
		t.Errorf("params = %v", p)
	}
	if got, ok := e.mem.Get(key); !ok || !bytes.Equal(got, body) {
		t.Error("payload não gravado sob a chave do corpo")
	}
	var doc struct{ ID, Dataref, Traceparent string }
	got, ok := e.mem.Get(payload.EventKey(p["event-id"]))
	if err := json.Unmarshal(got, &doc); !ok || err != nil ||
		doc.ID != p["event-id"] || doc.Dataref != p["dataref"] || doc.Traceparent != p["traceparent"] {
		t.Errorf("evento normalizado = %s (ok=%v, err=%v)", got, ok, err)
	}
	ls := lines(t, e.audit.Bytes())
	for _, l := range ls {
		if l.EventID != p["event-id"] || l.TraceID != p["traceparent"][3:35] || l.Workflow != name || l.BodySHA256 != shaHex(body) {
			t.Errorf("linha = %+v", l)
		}
	}

	e.want(t, e.post(body), 200, "received", "accepted", "received", "duplicate")
	if len(e.fake.Names()) != 1 {
		t.Error("reentrega criou outro Workflow")
	}
}

// Review Focus 5
func TestSameAlertTwiceInBatch(t *testing.T) {
	e := newEnv(t, nil)
	e.want(t, e.post(batch(t, "f1", "f1")), 202, "received", "received", "accepted", "duplicate")
	if len(e.fake.Names()) != 1 {
		t.Errorf("workflows = %v", e.fake.Names())
	}
}

// Review Focus 1 e 3
func TestSchema(t *testing.T) {
	bad := strings.Replace(string(fixture(t)), `"service": "pay-query-ms"`, `"service": "SEGREDO ruim"`, 1)
	cases := map[string][]byte{
		"alerts vazio":     []byte(`{"alerts":[]}`),
		"não JSON":         []byte("isto não é json"),
		"não UTF-8":        []byte("{\"alerts\":\xff}"),
		"service inválido": []byte(bad),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.want(t, e.post(body), 400, "rejected:schema")
			if l := lines(t, e.audit.Bytes())[0]; l.BodySHA256 != shaHex(body) || l.EventID != "" {
				t.Errorf("linha = %+v", l)
			}
			if len(e.fake.Names()) != 0 {
				t.Error("despachou lote inválido")
			}
		})
	}
}

func TestDispatchFailureThenRetry(t *testing.T) {
	e := newEnv(t, nil)
	body := fixture(t)
	e.fake.FailNext(1)
	e.want(t, e.post(body), 502, "received", "error:dispatch")
	if len(e.fake.Names()) != 0 {
		t.Fatal("falha criou Workflow")
	}
	e.want(t, e.post(body), 202, "received", "error:dispatch", "received", "accepted")
}

func TestStoreFailure(t *testing.T) {
	e := newEnv(t, nil)
	e.mem.FailNext(1)
	e.want(t, e.post(batch(t, "f1", "f2")), 502, "received", "received", "error:store", "error:store")
	if len(e.fake.Names()) != 0 {
		t.Error("despachou sem payload gravado")
	}
}

// eventFail faz falhar só os Put do evento normalizado.
type eventFail struct{ *payload.Memory }

func (s eventFail) Put(ctx context.Context, key string, b []byte) error {
	if strings.HasPrefix(key, "events/") {
		return errors.New("injected")
	}
	return s.Memory.Put(ctx, key, b)
}

func TestEventStoreFailure(t *testing.T) {
	mem := payload.NewMemory()
	e := newEnv(t, func(d *Deps) { d.Store = eventFail{mem} })
	e.want(t, e.post(batch(t, "f1", "f2")), 502, "received", "received", "error:store", "error:store")
	if len(e.fake.Names()) != 0 {
		t.Error("despachou sem evento gravado")
	}
}

func TestEventPerAlert(t *testing.T) {
	e := newEnv(t, nil)
	e.want(t, e.post(batch(t, "f1", "f2")), 202, "received", "received", "accepted", "accepted")
	for _, fp := range []string{"f1", "f2"} {
		got, ok := e.mem.Get(payload.EventKey(id(fp)))
		if !ok || !strings.Contains(string(got), id(fp)) {
			t.Errorf("evento %s não gravado: %s", fp, got)
		}
	}
}

func TestMixedBatch(t *testing.T) {
	e := newEnv(t, nil)
	body := batch(t, "f1", "f2")
	e.fake.FailNext(1)
	e.want(t, e.post(body), 502, "received", "received", "error:dispatch", "accepted")
	if n := e.fake.Names(); !slices.Equal(n, []string{dispatch.Name("triage", source, id("f2"))}) {
		t.Fatalf("workflows = %v", n)
	}
	e.want(t, e.post(body), 202, "received", "received", "error:dispatch", "accepted",
		"received", "received", "accepted", "duplicate")
	if len(e.fake.Names()) != 2 {
		t.Errorf("workflows = %v", e.fake.Names())
	}
}

func TestThrottled(t *testing.T) {
	sem := limits.NewSemaphore(1)
	e := newEnv(t, func(d *Deps) { d.Sem = sem })
	sem.TryAcquire()
	e.want(t, e.post(fixture(t)), 429, "received", "throttled")
	if len(e.fake.Names()) != 0 {
		t.Error("despachou com semáforo cheio")
	}
}

// Com vaga para um só, o lote de dois passa porque cada alerta solta a vaga ao terminar.
func TestSemaphoreReleasedPerAlert(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Sem = limits.NewSemaphore(1) })
	e.want(t, e.post(batch(t, "f1", "f2")), 202, "received", "received", "accepted", "accepted")
}

func TestDailyCap(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Cap = limits.NewDailyCap(0, func() time.Time { return t0 }) })
	e.want(t, e.post(fixture(t)), 200, "received", "dropped:daily_cap")
	if len(e.fake.Names()) != 0 {
		t.Error("despachou além do teto")
	}
}

// flaky aceita as primeiras failAt-1 escritas e recusa as demais sem escrever nada.
type flaky struct {
	buf       bytes.Buffer
	n, failAt int
}

func (f *flaky) Write(p []byte) (int, error) {
	if f.n++; f.n >= f.failAt {
		return 0, errors.New("disco cheio")
	}
	return f.buf.Write(p)
}

// Review Focus 4
func TestAuditFailure(t *testing.T) {
	t.Run("received falha", func(t *testing.T) {
		w := &flaky{failAt: 1}
		e := newEnv(t, func(d *Deps) { d.Audit = audit.New(w) })
		body := fixture(t)
		if c := e.post(body); c != 500 {
			t.Errorf("status = %d", c)
		}
		if len(e.fake.Names()) != 0 {
			t.Error("despachou sem linha received")
		}
		if _, ok := e.mem.Get(payload.Key(t0, body)); ok {
			t.Error("gravou o payload sem linha received")
		}
	})
	t.Run("desfecho falha", func(t *testing.T) {
		w := &flaky{failAt: 2}
		e := newEnv(t, func(d *Deps) { d.Audit = audit.New(w) })
		if c := e.post(fixture(t)); c != 500 {
			t.Errorf("status = %d", c)
		}
		n := e.fake.Names()
		ls := lines(t, w.buf.Bytes())
		if len(n) != 1 || len(ls) != 1 || ls[0].Decision != "received" || ls[0].EventID != id("a1b2c3d4e5f60718") {
			t.Errorf("workflows = %v, auditoria = %+v", n, ls)
		}
	})
	t.Run("rejeição sem auditoria", func(t *testing.T) {
		e := newEnv(t, func(d *Deps) { d.Audit = audit.New(&flaky{failAt: 1}) })
		if c := e.postRaw(fixture(t), "", ""); c != 500 {
			t.Errorf("status = %d", c)
		}
	})
}

func TestNoBodyTextInAuditOrLogs(t *testing.T) {
	b := strings.Replace(string(fixture(t)), "Texto livre do emissor", "CANARIO-D3", 1)
	b = strings.Replace(b, `"unit": "s",`, `"unit": "s", "pod": "CANARIO-D3",`, 1)
	b = strings.Replace(b, `"message": "texto livre"`, `"message": "CANARIO-D3"`, 1)
	body := []byte(b)
	bad := []byte(strings.Replace(b, `"service": "pay-query-ms"`, `"service": "CANARIO-D3 x"`, 1))

	e := newEnv(t, nil)
	e.post(body)
	e.post(body)
	e.post(bad)
	e.postRaw(body, "1", "sha256=00")
	e.want(t, 401, 401, "received", "accepted", "received", "duplicate", "rejected:schema", "rejected:auth")
	for _, out := range []string{e.audit.String(), e.logs.String()} {
		if strings.Contains(out, "CANARIO-D3") {
			t.Errorf("vazou o canário: %s", out)
		}
	}
	if e.logs.Len() == 0 {
		t.Error("nenhum log escrito")
	}
	for _, n := range e.fake.Names() {
		for _, v := range e.fake.Params(n) {
			if strings.Contains(v, "CANARIO-D3") {
				t.Errorf("vazou o canário nos parâmetros: %s", v)
			}
		}
	}
}
