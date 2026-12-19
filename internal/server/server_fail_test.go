package server

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/open-eda-labs/intake-adapter/internal/audit"
	"github.com/open-eda-labs/intake-adapter/internal/limits"
)

// errDispatcher falha todo Submit com o erro dado.
type errDispatcher struct{ err error }

func (d errDispatcher) Submit(context.Context, string, map[string]string) error { return d.err }

type errStore struct{ err error }

func (s errStore) Put(context.Context, string, []byte) error { return s.err }

// hang só volta quando o contexto acaba.
type hang struct{}

func (hang) Submit(ctx context.Context, _ string, _ map[string]string) error {
	<-ctx.Done()
	return ctx.Err()
}
func (hang) Put(ctx context.Context, _ string, _ []byte) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestDispatchErrorLoggedAsCodeOnly(t *testing.T) {
	cases := map[string]struct {
		err  error
		want string
	}{
		"grpc":     {status.Error(codes.Unavailable, "CANARIO-D3 corpo do alerta"), "Unavailable"},
		"nao-grpc": {errors.New("CANARIO-D3 corpo do alerta"), "*errors.errorString"},
	}
	for nome, c := range cases {
		t.Run(nome, func(t *testing.T) {
			e := newEnv(t, func(d *Deps) { d.Dispatcher = errDispatcher{c.err} })
			e.want(t, e.post(batch(t, "f1")), 502, "received", "error:dispatch")
			out := e.logs.String()
			for _, s := range []string{c.want, id("f1"), "despacho falhou"} {
				if !strings.Contains(out, s) {
					t.Errorf("log sem %q:\n%s", s, out)
				}
			}
			if strings.Contains(out, "CANARIO-D3") || strings.Contains(out, "corpo do alerta") {
				t.Errorf("log vazou a mensagem do erro:\n%s", out)
			}
		})
	}
}

func TestStoreErrorLoggedAsCodeOnly(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Store = errStore{status.Error(codes.PermissionDenied, "CANARIO-D3 corpo")} })
	e.want(t, e.post(batch(t, "f1")), 502, "received", "error:store")
	out := e.logs.String()
	for _, s := range []string{"PermissionDenied", id("f1"), "payload não gravado"} {
		if !strings.Contains(out, s) {
			t.Errorf("log sem %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, "CANARIO-D3") {
		t.Errorf("log vazou a mensagem do erro:\n%s", out)
	}
}

func TestHangingCallsTimeOut(t *testing.T) {
	cases := map[string]func(*Deps){
		"dispatch": func(d *Deps) { d.Dispatcher = hang{} },
		"store":    func(d *Deps) { d.Store = hang{} },
	}
	for nome, mod := range cases {
		t.Run(nome, func(t *testing.T) {
			e := newEnv(t, func(d *Deps) { mod(d); d.CallTimeout = 30 * time.Millisecond })
			start := time.Now()
			code := e.post(batch(t, "f1"))
			if code != 502 {
				t.Errorf("status = %d, quer 502", code)
			}
			if el := time.Since(start); el > 5*time.Second {
				t.Errorf("demorou %s, o timeout não valeu", el)
			}
			if !strings.Contains(e.logs.String(), "DeadlineExceeded") {
				t.Errorf("log sem DeadlineExceeded:\n%s", e.logs.String())
			}
		})
	}
}

// Alerta barrado pelo semáforo não pode gastar unidade do teto diário.
func TestThrottledDoesNotBurnDailyCap(t *testing.T) {
	sem := limits.NewSemaphore(1)
	e := newEnv(t, func(d *Deps) {
		d.Sem = sem
		d.Cap = limits.NewDailyCap(1, func() time.Time { return t0 })
	})
	sem.TryAcquire()
	e.want(t, e.post(batch(t, "f1")), 429, "received", "throttled")
	sem.Release()
	e.want(t, e.post(batch(t, "f1")), 202, "received", "throttled", "received", "accepted")
}

// fillSem enche o semáforo na escrita da auditoria que registra o primeiro alerta
// do lote, para o segundo levar throttled.
type fillSem struct {
	w   *bytes.Buffer
	sem *limits.Semaphore
	n   int
}

func (f *fillSem) Write(p []byte) (int, error) {
	f.n++
	if f.n == 3 { // received, received, decisão do primeiro alerta
		f.sem.TryAcquire()
	}
	return f.w.Write(p)
}

func TestBatchThrottledAndDispatchErrorIs502(t *testing.T) {
	sem := limits.NewSemaphore(1)
	buf := &bytes.Buffer{}
	e := newEnv(t, func(d *Deps) {
		d.Sem = sem
		d.Audit = audit.New(&fillSem{w: buf, sem: sem})
	})
	e.audit = buf
	e.fake.FailNext(1)
	e.want(t, e.post(batch(t, "f1", "f2")), 502, "received", "received", "error:dispatch", "throttled")
}

// probe guarda quanto tempo restava no contexto de cada chamada externa.
type probe struct{ submit, put time.Duration }

func (p *probe) Submit(ctx context.Context, _ string, _ map[string]string) error {
	d, _ := ctx.Deadline()
	p.submit = time.Until(d)
	return nil
}

func (p *probe) Put(ctx context.Context, _ string, _ []byte) error {
	d, _ := ctx.Deadline()
	p.put = time.Until(d)
	return nil
}

func TestCallTimeoutDefaults(t *testing.T) {
	// zero cai no padrão de 10 s; qualquer valor positivo, até 1 ns, vale como veio.
	for nome, c := range map[string]struct {
		timeout  time.Duration
		min, max time.Duration
	}{
		"zero usa o padrão":   {0, 9 * time.Second, callTimeout},
		"negativo usa padrão": {-time.Second, 9 * time.Second, callTimeout},
		"1 ns vale como veio": {1, -time.Hour, time.Second},
	} {
		p := &probe{}
		e := newEnv(t, func(d *Deps) { d.Dispatcher, d.Store, d.CallTimeout = p, p, c.timeout })
		e.post(batch(t, "f1"))
		for what, got := range map[string]time.Duration{"submit": p.submit, "put": p.put} {
			if got < c.min || got > c.max {
				t.Errorf("%s/%s: restava %s, esperava entre %s e %s", nome, what, got, c.min, c.max)
			}
		}
	}
}

func TestNilKillNeverDrops(t *testing.T) {
	e := newEnv(t, func(d *Deps) { d.Kill = nil })
	e.want(t, e.post(batch(t, "f1")), 202, "received", "accepted")
}
