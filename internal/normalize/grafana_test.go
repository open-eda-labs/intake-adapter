package normalize

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/contract"
)

const (
	tp  = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	ref = "s3://alert-payloads/grafana/2026-11-14/9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08.json"
)

func opts() Options {
	return Options{
		Instance:    "lab",
		DataRef:     ref,
		Now:         func() time.Time { return time.Date(2026, 11, 14, 14, 20, 5, 0, time.UTC) },
		Traceparent: func() string { return tp },
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func one(t *testing.T, body []byte) (Alert, map[string]any) {
	t.Helper()
	as, err := FromGrafana(body, opts())
	if err != nil || len(as) != 1 {
		t.Fatalf("as=%v err=%v", as, err)
	}
	if err := contract.Validate(as[0].Doc); err != nil {
		t.Fatalf("Doc inválido: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(as[0].Doc, &m); err != nil {
		t.Fatal(err)
	}
	return as[0], m
}

func TestFiring(t *testing.T) {
	a, m := one(t, fixture(t, "grafana-firing.json"))
	if a.ID != "a1b2c3d4e5f60718:20261114T142000Z:firing" || a.Source != "/grafana/lab" {
		t.Fatalf("%+v", a)
	}
	if m["type"] != "io.github.open-eda-labs.alert.firing" || m["traceparent"] != tp ||
		m["dataref"] != ref || m["subject"] != "pay-query-ms" || m["time"] != "2026-11-14T14:20:05Z" {
		t.Fatalf("%v", m)
	}
	d := m["data"].(map[string]any)
	if _, ok := d["ends_at"]; ok { // Review Focus 2: endsAt zero do Grafana não é fim
		t.Fatal("ends_at presente em firing")
	}
	if d["rule_id"] != "demo-latency-p95" || d["observed_value"] != 1.84 || d["threshold"] != 0.5 ||
		d["unit"] != "s" || d["metric"] != "http_server_requests_seconds" || d["severity"] != "high" {
		t.Fatalf("%v", d)
	}
}

func TestResolved(t *testing.T) {
	a, m := one(t, fixture(t, "grafana-resolved.json"))
	if a.ID != "a1b2c3d4e5f60718:20261114T142000Z:resolved" {
		t.Fatal(a.ID)
	}
	if m["type"] != "io.github.open-eda-labs.alert.resolved" ||
		m["data"].(map[string]any)["ends_at"] != "2026-11-14T14:40:00Z" {
		t.Fatalf("%v", m)
	}
}

func TestInvalidBodies(t *testing.T) {
	for name, b := range map[string][]byte{
		"vazio":    []byte(`{"alerts":[]}`),
		"nao-json": []byte("isto não é JSON"),
		"utf8":     []byte("{\"alerts\":[{\"status\":\"firing\",\"labels\":{\"service\":\"a\xff\"}}]}"),
		"status":   []byte(`{"alerts":[{"status":"x","fingerprint":"f","startsAt":"2026-11-14T14:20:00Z"}]}`),
	} {
		if _, err := FromGrafana(b, opts()); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFallbacks(t *testing.T) {
	body := string(fixture(t, "grafana-firing.json"))
	b := strings.Replace(body, "Latência p95 alta (pay-query-ms)", "Regra: com/dois pontos", 1)
	b = strings.Replace(b, `"severity": "high"`, `"severity": "bizarra"`, 1)
	_, m := one(t, []byte(b))
	d := m["data"].(map[string]any)
	if d["rule_name"] != "demo-latency-p95" || d["severity"] != "unknown" {
		t.Fatalf("%v", d)
	}
}

func TestCanary(t *testing.T) {
	body := string(fixture(t, "grafana-firing.json"))
	b := strings.Replace(body, "Texto livre do emissor", "CANARIO-D3", 1)
	b = strings.Replace(b, `"unit": "s",`, `"unit": "s", "extra": "CANARIO-D3", "pod": "CANARIO-D3",`, 1)
	b = strings.Replace(b, `"message": "texto livre"`, `"message": "CANARIO-D3"`, 1)
	a, _ := one(t, []byte(b))
	if strings.Contains(string(a.Doc), "CANARIO-D3") {
		t.Fatal("canário vazou")
	}
}

func TestBatchRejectedWithoutLeak(t *testing.T) {
	body := string(fixture(t, "grafana-firing.json"))
	i := strings.Index(body, `"alerts": [`) + len(`"alerts": [`)
	j := strings.Index(body, `],
  "groupLabels"`)
	bad := strings.Replace(body[i:j], `"service": "pay-query-ms"`, `"service": "SEGREDO ruim"`, 1)
	_, err := FromGrafana([]byte(body[:i]+body[i:j]+","+bad+body[j:]), opts())
	if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "SEGREDO") {
		t.Fatalf("%v", err)
	}
}

func TestValuesAndThresholdLenient(t *testing.T) {
	body := string(fixture(t, "grafana-firing.json"))
	for name, c := range map[string][2]string{
		"values-null":   {`"values": {"B": 1.84}`, `"values": {"B": null}`},
		"values-string": {`"values": {"B": 1.84}`, `"values": {"B": "x"}`},
		"values-1e999":  {`"values": {"B": 1.84}`, `"values": {"B": 1e999}`},
		"values-dois":   {`"values": {"B": 1.84}`, `"values": {"B": 1, "C": 2}`},
		"thr-NaN":       {`"threshold": "0.5"`, `"threshold": "NaN"`},
		"thr-Inf":       {`"threshold": "0.5"`, `"threshold": "Inf"`},
		"thr-+Inf":      {`"threshold": "0.5"`, `"threshold": "+Inf"`},
		"thr--Inf":      {`"threshold": "0.5"`, `"threshold": "-Inf"`},
		"values-bool":   {`"values": {"B": 1.84}`, `"values": {"B": true}`},
		"values-array":  {`"values": {"B": 1.84}`, `"values": {"B": [1]}`},
		"values-objeto": {`"values": {"B": 1.84}`, `"values": {"B": {}}`},
		"values-vazio":  {`"values": {"B": 1.84}`, `"values": {}`},
		"values-lista":  {`"values": {"B": 1.84}`, `"values": [1]`},
		"thr-hex":       {`"threshold": "0.5"`, `"threshold": "0x1p-2"`},
	} {
		_, m := one(t, []byte(strings.Replace(body, c[0], c[1], 1)))
		d := m["data"].(map[string]any)
		key := "observed_value"
		if strings.HasPrefix(name, "thr") {
			key = "threshold"
		}
		if _, ok := d[key]; ok {
			t.Errorf("%s: %s presente: %v", name, key, d[key])
		}
	}
}

func TestFingerprintHexOnly(t *testing.T) {
	good := string(fixture(t, "grafana-firing.json"))
	if !strings.Contains(good, `"a1b2c3d4e5f60718"`) {
		t.Fatal("fixture sem o fingerprint esperado")
	}
	for _, fp := range []string{"", "A1B2", "xyz", "ignore.as.instrucoes", "a1:b2", "a1b2\n", strings.Repeat("a", 65)} {
		body := strings.Replace(good, `"a1b2c3d4e5f60718"`, `"`+fp+`"`, 1)
		if _, err := FromGrafana([]byte(body), opts()); !errors.Is(err, ErrInvalid) {
			t.Errorf("fingerprint %q: err = %v, quer ErrInvalid", fp, err)
		}
	}
	body := strings.Replace(good, `"a1b2c3d4e5f60718"`, `"`+strings.Repeat("f", 64)+`"`, 1)
	if _, err := FromGrafana([]byte(body), opts()); err != nil {
		t.Errorf("64 hex deveria passar: %v", err)
	}
}

func TestObservedNumbers(t *testing.T) {
	body := string(fixture(t, "grafana-firing.json"))
	for lit, want := range map[string]float64{"-1.5": -1.5, "0": 0, "9": 9, "1e2": 100, "-0": 0} {
		_, m := one(t, []byte(strings.Replace(body, `"values": {"B": 1.84}`, `"values": {"B": `+lit+`}`, 1)))
		if got, ok := m["data"].(map[string]any)["observed_value"]; !ok || got != want {
			t.Errorf("values %s: observed_value = %v (%v), quer %v", lit, got, ok, want)
		}
	}
}

// Só resolved com fim de verdade leva ends_at: o contrato exige o campo em resolved,
// então tempo zero ou texto ilegível reprovam o alerta; firing nunca o leva.
func TestEndsAtOnlyForRealResolved(t *testing.T) {
	firing := string(fixture(t, "grafana-firing.json"))
	resolved := string(fixture(t, "grafana-resolved.json"))
	const real = `"endsAt": "2026-11-14T14:40:00Z"`
	_, m := one(t, []byte(strings.Replace(firing, `"endsAt": "0001-01-01T00:00:00Z"`, real, 1)))
	if v, ok := m["data"].(map[string]any)["ends_at"]; ok {
		t.Errorf("firing com endsAt real levou ends_at %v", v)
	}
	for nome, end := range map[string]string{"zero": "0001-01-01T00:00:00Z", "ilegível": "ontem", "vazio": ""} {
		_, err := FromGrafana([]byte(strings.Replace(resolved, real, `"endsAt": "`+end+`"`, 1)), opts())
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("resolved com endsAt %s: err = %v, quer ErrInvalid", nome, err)
		}
	}
	_, m = one(t, []byte(strings.Replace(resolved, real, `"endsAt": "0002-01-01T00:00:00Z"`, 1)))
	if v := m["data"].(map[string]any)["ends_at"]; v != "0002-01-01T00:00:00Z" {
		t.Errorf("resolved com ano 2: ends_at = %v", v)
	}
}

func TestNewTraceparent(t *testing.T) {
	a, b := NewTraceparent(), NewTraceparent()
	if !regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-01$`).MatchString(a) || a == b {
		t.Fatalf("traceparents = %q, %q", a, b)
	}
}
