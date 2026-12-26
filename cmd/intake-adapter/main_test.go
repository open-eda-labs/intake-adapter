package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func minimal() map[string]string {
	return map[string]string{
		"INTAKE_SECRET": "s3gr3d0-que-nao-pode-vazar", "INTAKE_ARGO_SERVER": "argo-server.argo:2746",
		"INTAKE_ARGO_TOKEN": "t0k3n-que-nao-pode-vazar", "MINIO_ENDPOINT": "minio.minio:9000",
		"MINIO_ACCESS_KEY": "intake", "MINIO_SECRET_KEY": "m1n10-que-nao-pode-vazar",
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	c, err := loadConfig(envOf(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if c.addr != ":8080" || c.sigHeader != "X-Grafana-Alerting-Signature" || c.tsHeader != "X-Grafana-Alerting-Timestamp" ||
		!c.requireTS || c.instance != "lab" || c.maxBody != 262144 || c.maxInflight != 16 || c.dailyCap != 5000 ||
		c.killFile != "/etc/intake/flags/kill" || c.auditFile != "" || c.argo.Namespace != "argo" ||
		c.argo.Template != "alert-triage" || c.argo.InsecureSkipVerify || c.bucket != "alert-payloads" || !c.minioSecure ||
		len(c.githubRepos) != 0 || c.githubToken != "" || c.ciTemplate != "ci-fix" {
		t.Errorf("padrões = %+v", c)
	}
}

func TestLoadConfigGitHub(t *testing.T) {
	m := minimal()
	m["INTAKE_GITHUB_REPOS"] = "open-eda-labs/pay-command-ms, open-eda-labs/pay-spi-sim"
	m["INTAKE_GITHUB_TOKEN"] = "gh-que-nao-pode-vazar"
	m["INTAKE_CI_TEMPLATE"] = "ci-fix-v2"
	c, err := loadConfig(envOf(m))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.githubRepos, ",") != "open-eda-labs/pay-command-ms,open-eda-labs/pay-spi-sim" ||
		c.githubToken != "gh-que-nao-pode-vazar" || c.ciTemplate != "ci-fix-v2" {
		t.Errorf("config = %+v", c)
	}
}

func TestLoadConfigGitHubErrors(t *testing.T) {
	for name, tc := range map[string]struct{ repos, token, want string }{
		"sem token":      {"open-eda-labs/pay-command-ms", "", "INTAKE_GITHUB_TOKEN"},
		"sem dono":       {"pay-command-ms", "gh-que-nao-pode-vazar", "INTAKE_GITHUB_REPOS"},
		"vazio no meio":  {"open-eda-labs/a,,open-eda-labs/b", "gh-que-nao-pode-vazar", "INTAKE_GITHUB_REPOS"},
		"com caminho":    {"open-eda-labs/a/../b", "gh-que-nao-pode-vazar", "INTAKE_GITHUB_REPOS"},
		"token sem repo": {"", "gh-que-nao-pode-vazar", "INTAKE_GITHUB_REPOS"},
	} {
		t.Run(name, func(t *testing.T) {
			m := minimal()
			m["INTAKE_GITHUB_REPOS"], m["INTAKE_GITHUB_TOKEN"] = tc.repos, tc.token
			_, err := loadConfig(envOf(m))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("erro = %v, quer citar %s", err, tc.want)
			}
			if strings.Contains(err.Error(), "vazar") {
				t.Errorf("erro expõe segredo: %v", err)
			}
		})
	}
}

func TestLoadConfigOverrides(t *testing.T) {
	m := minimal()
	m["INTAKE_ARGO_INSECURE"] = "true"
	m["INTAKE_REQUIRE_TIMESTAMP"] = "false"
	m["MINIO_SECURE"] = "false"
	m["INTAKE_MAX_INFLIGHT"] = "4"
	c, err := loadConfig(envOf(m))
	if err != nil {
		t.Fatal(err)
	}
	if !c.argo.InsecureSkipVerify || c.requireTS || c.minioSecure || c.maxInflight != 4 {
		t.Errorf("config = %+v", c)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	cases := map[string]struct{ key, val, want string }{
		"sem segredo":      {"INTAKE_SECRET", "", "INTAKE_SECRET"},
		"sem argo":         {"INTAKE_ARGO_SERVER", "", "INTAKE_ARGO_SERVER"},
		"sem token":        {"INTAKE_ARGO_TOKEN", "", "INTAKE_ARGO_TOKEN"},
		"sem minio":        {"MINIO_ENDPOINT", "", "MINIO_ENDPOINT"},
		"sem access key":   {"MINIO_ACCESS_KEY", "", "MINIO_ACCESS_KEY"},
		"sem secret key":   {"MINIO_SECRET_KEY", "", "MINIO_SECRET_KEY"},
		"inflight zero":    {"INTAKE_MAX_INFLIGHT", "0", "INTAKE_MAX_INFLIGHT"},
		"inflight texto":   {"INTAKE_MAX_INFLIGHT", "muitos", "INTAKE_MAX_INFLIGHT"},
		"teto negativo":    {"INTAKE_DAILY_CAP", "-1", "INTAKE_DAILY_CAP"},
		"corpo zero":       {"INTAKE_MAX_BODY", "0", "INTAKE_MAX_BODY"},
		"bool inválido":    {"INTAKE_ARGO_INSECURE", "talvez", "INTAKE_ARGO_INSECURE"},
		"timestamp ruim":   {"INTAKE_REQUIRE_TIMESTAMP", "sim", "INTAKE_REQUIRE_TIMESTAMP"},
		"minio secure mau": {"MINIO_SECURE", "x", "MINIO_SECURE"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m := minimal()
			m[tc.key] = tc.val
			_, err := loadConfig(envOf(m))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("erro = %v, quer citar %s", err, tc.want)
			}
			for _, v := range minimal() {
				if strings.Contains(v, "vazar") && strings.Contains(err.Error(), v) {
					t.Errorf("erro expõe segredo: %v", err)
				}
			}
		})
	}
}

func TestLoadConfigAcceptsOne(t *testing.T) {
	m := minimal()
	m["INTAKE_MAX_INFLIGHT"], m["INTAKE_DAILY_CAP"], m["INTAKE_MAX_BODY"] = "1", "1", "1"
	c, err := loadConfig(envOf(m))
	if err != nil || c.maxInflight != 1 || c.dailyCap != 1 || c.maxBody != 1 {
		t.Fatalf("config = %+v, err = %v", c, err)
	}
}

func TestNewGitHubClient(t *testing.T) {
	if c := newGitHubClient(); c.Timeout != 10*time.Second {
		t.Errorf("timeout = %v", c.Timeout)
	}
}

func TestNewHTTPServer(t *testing.T) {
	h := http.NewServeMux()
	srv := newHTTPServer(":1234", h)
	if srv.Addr != ":1234" || srv.Handler != h ||
		srv.ReadHeaderTimeout != 5*time.Second || srv.ReadTimeout != 15*time.Second ||
		srv.WriteTimeout != 60*time.Second || srv.IdleTimeout != 120*time.Second {
		t.Errorf("servidor = %+v", srv)
	}
}

// syncBuf é um bytes.Buffer que aguenta o servidor escrevendo enquanto o teste lê.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

// sobe roda run em segundo plano e espera o /healthz responder.
type sobe struct {
	addr     string
	out, err *syncBuf
	cancel   context.CancelFunc
	done     chan error
	killFile string
}

func start(t *testing.T, extra map[string]string) *sobe {
	t.Helper()
	m := minimal()
	s := &sobe{addr: freeAddr(t), out: &syncBuf{}, err: &syncBuf{}, done: make(chan error, 1)}
	s.killFile = filepath.Join(t.TempDir(), "kill")
	m["INTAKE_ADDR"], m["INTAKE_KILL_FILE"] = s.addr, s.killFile
	for k, v := range extra {
		m[k] = v
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	t.Cleanup(cancel)
	go func() { s.done <- run(ctx, envOf(m), s.out, s.err) }()
	for range 200 {
		if r, err := http.Get("http://" + s.addr + "/healthz"); err == nil {
			_ = r.Body.Close()
			return s
		}
		select {
		case err := <-s.done:
			t.Fatalf("run terminou na subida: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
	}
	t.Fatal("adapter não subiu")
	return nil
}

func (s *sobe) stop(t *testing.T) error {
	t.Helper()
	s.cancel()
	select {
	case err := <-s.done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("run não parou")
		return nil
	}
}

func mac(secret, ts string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	if ts != "" {
		m.Write([]byte(ts + ":"))
	}
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func (s *sobe) post(t *testing.T, body []byte, hdr map[string]string) int {
	t.Helper()
	r, _ := http.NewRequest(http.MethodPost, "http://"+s.addr+"/v1/grafana", bytes.NewReader(body))
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func signed(ts time.Time, body []byte) map[string]string {
	t := strconv.FormatInt(ts.Unix(), 10)
	return map[string]string{
		"X-Grafana-Alerting-Timestamp": t, "X-Grafana-Alerting-Signature": mac("s3gr3d0-que-nao-pode-vazar", t, body),
	}
}

func TestRunServesAndStops(t *testing.T) {
	s := start(t, nil)
	body := []byte("isto não é JSON")
	if code := s.post(t, body, nil); code != http.StatusUnauthorized {
		t.Errorf("sem assinatura: %d, quer 401", code)
	}
	// janela de 5 min: 4 min passa pela assinatura e cai no schema, 6 min não
	if code := s.post(t, body, signed(time.Now().Add(-4*time.Minute), body)); code != http.StatusBadRequest {
		t.Errorf("ts de 4 min atrás: %d, quer 400", code)
	}
	if code := s.post(t, body, signed(time.Now().Add(-6*time.Minute), body)); code != http.StatusUnauthorized {
		t.Errorf("ts de 6 min atrás: %d, quer 401", code)
	}
	if err := os.WriteFile(s.killFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := s.post(t, body, nil); code != http.StatusOK {
		t.Errorf("kill switch ligado: %d, quer 200", code)
	}
	if err := s.stop(t); err != nil {
		t.Fatalf("run = %v", err)
	}
	for _, d := range []string{"rejected:auth", "rejected:schema", "dropped:kill_switch"} {
		if !strings.Contains(s.out.String(), d) {
			t.Errorf("auditoria em stdout sem %s:\n%s", d, s.out.String())
		}
	}
	for _, l := range []string{`"msg":"ouvindo"`, `"msg":"parando"`} {
		if !strings.Contains(s.err.String(), l) {
			t.Errorf("log sem %s:\n%s", l, s.err.String())
		}
	}
	if strings.Contains(s.err.String(), "REQUIRE_TIMESTAMP") || strings.Contains(s.err.String(), "s3gr3d0") {
		t.Errorf("log com aviso indevido ou segredo:\n%s", s.err.String())
	}
}

func TestRunPollsGitHubWithTheToken(t *testing.T) {
	got := make(chan *http.Request, 4)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r
		_, _ = w.Write([]byte(`{"total_count": 0, "workflow_runs": []}`))
	}))
	defer gh.Close()
	old := githubAPI
	githubAPI = gh.URL
	defer func() { githubAPI = old }()
	s := start(t, map[string]string{"INTAKE_GITHUB_REPOS": "open-eda-labs/pay-command-ms", "INTAKE_GITHUB_TOKEN": "gh-que-nao-pode-vazar"})
	select {
	case r := <-got:
		if r.URL.Path != "/repos/open-eda-labs/pay-command-ms/actions/runs" || r.Header.Get("Authorization") != "Bearer gh-que-nao-pode-vazar" {
			t.Errorf("consulta = %s %v", r.URL, r.Header)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("o poller não consultou o GitHub")
	}
	if err := s.stop(t); err != nil {
		t.Fatalf("run = %v", err)
	}
	if strings.Contains(s.err.String(), "vazar") {
		t.Errorf("log com segredo:\n%s", s.err.String())
	}
}

func TestRunWithoutGitHubDoesNotPoll(t *testing.T) {
	s := start(t, nil)
	if err := s.stop(t); err != nil {
		t.Fatalf("run = %v", err)
	}
	if strings.Contains(s.err.String(), "poller") {
		t.Errorf("poller ligado sem repositórios:\n%s", s.err.String())
	}
}

func TestRunWithoutTimestampAuditsToFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.jsonl")
	s := start(t, map[string]string{
		"INTAKE_REQUIRE_TIMESTAMP": "false", "INTAKE_AUDIT_FILE": file, "INTAKE_MAX_BODY": "64",
		"INTAKE_SIG_HEADER": "X-S", "INTAKE_TS_HEADER": "X-T",
	})
	body := []byte("isto não é JSON")
	if code := s.post(t, body, map[string]string{"X-S": mac("s3gr3d0-que-nao-pode-vazar", "", body)}); code != http.StatusBadRequest {
		t.Errorf("assinatura só do corpo: %d, quer 400", code)
	}
	if code := s.post(t, bytes.Repeat([]byte("x"), 65), nil); code != http.StatusRequestEntityTooLarge {
		t.Errorf("corpo de 65 bytes com teto de 64: %d, quer 413", code)
	}
	if err := s.stop(t); err != nil {
		t.Fatalf("run = %v", err)
	}
	got, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(got), "rejected:schema") || !strings.Contains(string(got), "rejected:size") {
		t.Errorf("arquivo de auditoria = %q, err = %v", got, err)
	}
	if s.out.String() != "" {
		t.Errorf("com arquivo, stdout devia ficar sem auditoria: %q", s.out.String())
	}
	if !strings.Contains(s.err.String(), "INTAKE_REQUIRE_TIMESTAMP=false") {
		t.Errorf("sem o aviso de replay:\n%s", s.err.String())
	}
}

func TestRunStartupErrors(t *testing.T) {
	old := githubAPI
	githubAPI = "http://127.0.0.1:1" // nenhum teste consulta o GitHub de verdade
	defer func() { githubAPI = old }()
	dir := t.TempDir()
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	for nome, c := range map[string]struct {
		env  map[string]string
		want string
	}{
		"config":      {map[string]string{"INTAKE_SECRET": ""}, "configuração inválida"},
		"minio":       {map[string]string{"MINIO_ENDPOINT": "http://com/caminho"}, "payload:"},
		"bucket":      {map[string]string{"MINIO_BUCKET": "MAIÚSCULA"}, "payload: bucket"},
		"auditoria":   {map[string]string{"INTAKE_AUDIT_FILE": dir}, "auditoria:"},
		"porta presa": {map[string]string{"INTAKE_ADDR": busy.Addr().String()}, "address already in use"},
		"porta presa com poller": {map[string]string{
			"INTAKE_ADDR": busy.Addr().String(), "INTAKE_GITHUB_REPOS": "open-eda-labs/pay-command-ms",
			"INTAKE_GITHUB_TOKEN": "gh-que-nao-pode-vazar",
		}, "address already in use"},
	} {
		m := minimal()
		for k, v := range c.env {
			m[k] = v
		}
		err := run(context.Background(), envOf(m), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, quer citar %q", nome, err, c.want)
		}
	}
}

func TestExec(t *testing.T) {
	var stderr bytes.Buffer
	m := minimal()
	m["INTAKE_ARGO_SERVER"] = ""
	if code := exec(context.Background(), envOf(m), io.Discard, &stderr); code != 1 ||
		!strings.HasPrefix(stderr.String(), "intake-adapter: configuração inválida") {
		t.Errorf("config ruim: code=%d stderr=%q", code, stderr.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	m = minimal()
	m["INTAKE_ADDR"] = freeAddr(t)
	done := make(chan int, 1)
	var errw syncBuf
	go func() { done <- exec(ctx, envOf(m), io.Discard, &errw) }()
	for i := 0; i < 200 && !strings.Contains(errw.String(), "ouvindo"); i++ {
		time.Sleep(25 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("parada limpa deu código %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("exec não parou")
	}
}

// Os 30 s de Shutdown valem: com um pedido em voo, run espera em vez de devolver
// DeadlineExceeded na hora.
func TestServeWaitsForInflightRequests(t *testing.T) {
	s := start(t, nil)
	conn, err := net.Dial("tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// cabeçalho completo e corpo pela metade: o handler fica lendo o corpo
	_, _ = io.WriteString(conn, "POST /v1/grafana HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nabc")
	time.Sleep(100 * time.Millisecond)
	s.cancel()
	select {
	case err := <-s.done:
		t.Fatalf("run voltou com pedido em voo: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = conn.Close()
	select {
	case err := <-s.done:
		if err != nil {
			t.Errorf("run = %v, quer nil depois que o pedido terminou", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run não parou")
	}
}

// O canal do erro tem folga de 1: ao parar por ctx, a goroutine do ListenAndServe
// entrega ErrServerClosed e termina, em vez de ficar presa para sempre.
func TestServeLeavesNoGoroutine(t *testing.T) {
	s := start(t, nil)
	if err := s.stop(t); err != nil {
		t.Fatal(err)
	}
	var dump strings.Builder
	for range 100 {
		dump.Reset()
		_ = pprof.Lookup("goroutine").WriteTo(&dump, 1)
		if !strings.Contains(dump.String(), "intake-adapter.serve.func1") {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("goroutine do ListenAndServe ficou presa:\n%s", dump.String())
}
