package contract

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"testing"

	"sigs.k8s.io/yaml"
)

//go:embed examples.yaml
var examplesYAML []byte

// Cópia de triage-contract@69d165e79eab790b96632b6cdccdec5075aa88ba.
// Ao atualizar a cópia, troque o commit acima e o hash juntos; sem isso a cópia diverge da origem em silêncio.
const wantSHA = "2c3a3c753b6f8f1e624b68c46b4e1a3b302c340b8e57a4a0ecbca99c00c62fc0"

func TestCopyMatchesPinnedOrigin(t *testing.T) {
	h := sha256.New()
	h.Write([]byte("alert-event.yaml"))
	h.Write(schemaYAML)
	h.Write([]byte("examples.yaml"))
	h.Write(examplesYAML)
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		t.Fatalf("hash = %s, quer %s", got, wantSHA)
	}
}

func TestExamples(t *testing.T) {
	var ex []struct {
		Name  string          `json:"name"`
		Valid bool            `json:"valid"`
		Doc   json.RawMessage `json:"doc"`
	}
	if err := yaml.Unmarshal(examplesYAML, &ex); err != nil {
		t.Fatal(err)
	}
	if len(ex) == 0 {
		t.Fatal("sem exemplos")
	}
	for _, e := range ex {
		t.Run(e.Name, func(t *testing.T) {
			err := Validate(e.Doc)
			if e.Valid && err != nil {
				t.Fatalf("deveria passar: %v", err)
			}
			if !e.Valid && err == nil {
				t.Fatal("deveria falhar")
			}
		})
	}
}

// Prova que o motor impõe pattern com lookahead: dataref ruim tem de falhar, o bom passa.
func TestPatternEnforced(t *testing.T) {
	var ex []struct {
		Valid bool           `json:"valid"`
		Doc   map[string]any `json:"doc"`
	}
	if err := yaml.Unmarshal(examplesYAML, &ex); err != nil {
		t.Fatal(err)
	}
	var base map[string]any
	for _, e := range ex {
		if e.Valid {
			base = e.Doc
			break
		}
	}
	try := func(ref string) error {
		d := map[string]any{}
		for k, v := range base {
			d[k] = v
		}
		d["dataref"] = ref
		b, _ := json.Marshal(d)
		return Validate(b)
	}
	if err := try("s3://alert-payloads/grafana/x.json"); err != nil {
		t.Fatalf("bom deveria passar: %v", err)
	}
	for _, bad := range []string{"s3://b/../x.json", "s3://b/./x", "s3://b/x.json\n", "ftp://b/x", "s3://b/x?q=1"} {
		if try(bad) == nil {
			t.Errorf("dataref %q deveria falhar", bad)
		}
	}
}
