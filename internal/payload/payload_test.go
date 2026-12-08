package payload

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/contract"
	"sigs.k8s.io/yaml"
)

var day = time.Date(2026, 11, 14, 23, 30, 0, 0, time.FixedZone("x", -3*3600))

func TestKey(t *testing.T) {
	k := Key(day, []byte("a"))
	// 23:30 em -03:00 já é dia 15 em UTC; sha256("a") conhecido.
	want := "grafana/2026-11-15/ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb.json"
	if k != want {
		t.Fatalf("Key = %s", k)
	}
	if Key(day, []byte("b")) == k {
		t.Fatal("corpo diferente, mesma chave")
	}
	if DataRef("b", k) != "s3://b/"+k {
		t.Fatal("DataRef")
	}
}

func TestEventKey(t *testing.T) {
	// sha256("a") conhecido
	want := "events/ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb.json"
	if k := EventKey("a"); k != want {
		t.Fatalf("EventKey = %s", k)
	}
	if EventKey("b") == EventKey("a") {
		t.Fatal("id diferente, mesma chave")
	}
}

func validEvent(t *testing.T) map[string]any {
	raw, err := os.ReadFile("../contract/examples.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var ex []struct {
		Valid bool           `json:"valid"`
		Doc   map[string]any `json:"doc"`
	}
	if err := yaml.Unmarshal(raw, &ex); err != nil {
		t.Fatal(err)
	}
	for _, e := range ex {
		if e.Valid {
			return e.Doc
		}
	}
	t.Fatal("sem exemplo válido")
	return nil
}

func TestDataRefPassaNoSchema(t *testing.T) {
	for bucket, ok := range map[string]bool{"alert-payloads": true, "Alert": false, "alert_payloads": false} {
		ev := validEvent(t)
		ev["dataref"] = DataRef(bucket, Key(day, []byte("{}")))
		b, _ := json.Marshal(ev)
		if err := contract.Validate(b); (err == nil) != ok {
			t.Errorf("bucket %q: err = %v, quer ok=%v", bucket, err, ok)
		}
	}
}

func TestMemory(t *testing.T) {
	m, ctx := NewMemory(), context.Background()
	for range 2 {
		if err := m.Put(ctx, "k", []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if b, ok := m.Get("k"); !ok || string(b) != "v" {
		t.Fatalf("Get = %q %v", b, ok)
	}
	m.FailNext(1)
	if m.Put(ctx, "k2", []byte("v")) == nil {
		t.Fatal("deveria falhar")
	}
	if _, ok := m.Get("k2"); ok {
		t.Fatal("falha gravou")
	}
	if err := m.Put(ctx, "k2", []byte("v")); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryConcorrente(t *testing.T) {
	m := NewMemory()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { _ = m.Put(context.Background(), "k", []byte("v")); m.Get("k") })
	}
	wg.Wait()
}

// Só argumentos: o PutObject real exige um MinIO.
func TestNewMinioArgs(t *testing.T) {
	if _, err := NewMinio("", "a", "s", "b", false); err == nil {
		t.Error("endpoint vazio aceito")
	}
	for _, b := range []string{"", "Up", "a_b"} {
		if _, err := NewMinio("localhost:9000", "a", "s", b, false); err == nil {
			t.Errorf("bucket %q aceito", b)
		}
	}
	if _, err := NewMinio("localhost:9000", "a", "s", "alert-payloads", false); err != nil {
		t.Error(err)
	}
}
