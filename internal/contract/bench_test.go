package contract

import (
	"encoding/json"
	"testing"

	"sigs.k8s.io/yaml"
)

func BenchmarkValidate(b *testing.B) {
	var ex []struct {
		Valid bool            `json:"valid"`
		Doc   json.RawMessage `json:"doc"`
	}
	if err := yaml.Unmarshal(examplesYAML, &ex); err != nil {
		b.Fatal(err)
	}
	var doc []byte
	for _, e := range ex {
		if e.Valid {
			doc = e.Doc
			break
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := Validate(doc); err != nil {
			b.Fatal(err)
		}
	}
}
