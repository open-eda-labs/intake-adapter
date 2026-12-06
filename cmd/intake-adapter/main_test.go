package main

import (
	"strings"
	"testing"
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
		c.argo.Template != "alert-triage" || c.argo.InsecureSkipVerify || c.bucket != "alert-payloads" || !c.minioSecure {
		t.Errorf("padrões = %+v", c)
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
