package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/burstgen"
)

func TestUsageDoesNotLeakSecret(t *testing.T) {
	t.Setenv("INTAKE_SECRET", "SEGREDO-XYZ")
	var c burstgen.Config
	var secret string
	fs := newFlags(&c, &secret)
	var out bytes.Buffer
	fs.SetOutput(&out)
	fs.PrintDefaults()
	if strings.Contains(out.String(), "SEGREDO-XYZ") {
		t.Errorf("uso expõe o segredo:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "-secret") {
		t.Errorf("uso sem -secret:\n%s", out.String())
	}
}

func TestFlagDefaults(t *testing.T) {
	var c burstgen.Config
	var secret string
	if err := newFlags(&c, &secret).Parse(nil); err != nil {
		t.Fatal(err)
	}
	if c.URL != "http://localhost:8080/v1/grafana" || secret != "" || c.N != 500 || c.Duration != 10*time.Second ||
		c.Dup != 0.20 || c.Redeliver != 0.05 || c.Batch != 1 {
		t.Errorf("padrões = %+v secret=%q", c, secret)
	}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// roda executa run com o adapter de mentira em code (0 não sobe servidor) e devolve saída e código.
func roda(t *testing.T, code int, vars map[string]string, args ...string) (int, string, string) {
	t.Helper()
	if code != 0 {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		defer srv.Close()
		args = append([]string{"-url", srv.URL}, args...)
	}
	var out, errw bytes.Buffer
	exit := run(append([]string{"burst"}, args...), env(vars), &out, &errw)
	return exit, out.String(), errw.String()
}

func TestRunSuccess(t *testing.T) {
	for nome, c := range map[string]struct {
		vars map[string]string
		args []string
	}{
		"segredo por ambiente": {map[string]string{"INTAKE_SECRET": "s"}, nil},
		"segredo por flag":     {nil, []string{"-secret", "s"}},
		"flag vence ambiente":  {map[string]string{"INTAKE_SECRET": "outro"}, []string{"-secret", "s"}},
	} {
		exit, out, errw := roda(t, http.StatusAccepted, c.vars, append([]string{"-n", "4", "-duration", "5ms", "-dup", "0", "-redeliver", "0"}, c.args...)...)
		var res map[string]any
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("%s: saída não é JSON: %q", nome, out)
		}
		if exit != 0 || errw != "" || res["sent"] != 4.0 || res["accepted"] != 4.0 || res["failed"] != 0.0 ||
			res["lost"] != nil || res["duplicate_workflows"] != nil || !strings.Contains(res["note"].(string), "exigem a auditoria") {
			t.Errorf("%s: exit=%d stderr=%q res=%v", nome, exit, errw, res)
		}
	}
}

func TestRunFailuresExitOne(t *testing.T) {
	// uma única falha já basta para o código 1
	exit, out, _ := roda(t, http.StatusBadRequest, map[string]string{"INTAKE_SECRET": "s"}, "-n", "1", "-duration", "1ms", "-dup", "0", "-redeliver", "0")
	if exit != 1 || !strings.Contains(out, `"failed":1`) {
		t.Errorf("exit=%d out=%q", exit, out)
	}
}

func TestRunErrorFromBurst(t *testing.T) {
	exit, out, errw := roda(t, 0, map[string]string{"INTAKE_SECRET": "s"}, "-n", "0")
	if exit != 1 || out != "" || !strings.HasPrefix(errw, "burst: burstgen: parâmetros inválidos") {
		t.Errorf("exit=%d out=%q stderr=%q", exit, out, errw)
	}
}

func TestRunWithoutSecret(t *testing.T) {
	exit, out, errw := roda(t, 0, nil)
	if exit != 2 || out != "" || errw != "burst: segredo vazio; use -secret ou INTAKE_SECRET\n" {
		t.Errorf("exit=%d out=%q stderr=%q", exit, out, errw)
	}
}

func TestRunUsage(t *testing.T) {
	vars := map[string]string{"INTAKE_SECRET": "SEGREDO-XYZ"}
	exit, out, errw := roda(t, 0, vars, "-semsentido")
	if exit != 2 || out != "" || !strings.Contains(errw, "-semsentido") || !strings.Contains(errw, "-secret") {
		t.Errorf("flag inexistente: exit=%d out=%q stderr=%q", exit, out, errw)
	}
	exit, out, errw = roda(t, 0, vars, "-h")
	if exit != 0 || out != "" || !strings.Contains(errw, "-duration") || strings.Contains(errw, "SEGREDO-XYZ") {
		t.Errorf("-h: exit=%d out=%q stderr=%q", exit, out, errw)
	}
}
