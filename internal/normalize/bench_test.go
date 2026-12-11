package normalize

import (
	"os"
	"testing"
)

// BenchmarkFromGrafana inclui o contract.Validate de cada alerta, que é parte do custo.
func BenchmarkFromGrafana(b *testing.B) {
	body, err := os.ReadFile("testdata/grafana-firing.json")
	if err != nil {
		b.Fatal(err)
	}
	o := opts()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := FromGrafana(body, o); err != nil {
			b.Fatal(err)
		}
	}
}
