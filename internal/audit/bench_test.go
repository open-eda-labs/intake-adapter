package audit

import (
	"path/filepath"
	"testing"
	"time"
)

// BenchmarkAppend grava em arquivo de verdade: o custo é o Write sob o mutex.
func BenchmarkAppend(b *testing.B) {
	l, err := Open(filepath.Join(b.TempDir(), "audit.jsonl"))
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	e := Entry{Time: time.Now(), TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", EventID: "a1b2c3d4e5f60718:20261114T142000Z:firing", Decision: "accepted", Workflow: "triage-0123456789abcdef0123456789abcdef01234567"}
	b.ReportAllocs()
	for b.Loop() {
		if err := l.Append(e); err != nil {
			b.Fatal(err)
		}
	}
}
