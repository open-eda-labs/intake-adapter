package audit

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func entry(i int) Entry {
	return Entry{Time: time.Unix(1700000000+int64(i), 0), TraceID: "t", EventID: fmt.Sprint("e", i), Decision: "dispatched", Workflow: "triage-x"}
}

func TestConcurrentAppendVerifies(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = l.Append(entry(i)) }()
	}
	wg.Wait()
	if n := strings.Count(buf.String(), "\n"); n != 50 {
		t.Fatalf("linhas = %d", n)
	}
	if err := Verify(&buf); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyDetectsTamper(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf)
	for i := 0; i < 4; i++ {
		_ = l.Append(entry(i))
	}
	b := buf.Bytes()
	lines := bytes.SplitAfter(b, []byte("\n"))
	// troca um byte do event_id da linha 2: a quebra aparece no elo da linha 3
	off := len(lines[0]) + bytes.Index(lines[1], []byte("e1"))
	b[off] = 'X'
	err := Verify(bytes.NewReader(b))
	if err == nil || !strings.Contains(err.Error(), "linha 3") {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenResumesChain(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.jsonl")
	for _, n := range []int{3, 2} {
		l, err := Open(p)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			if err := l.Append(entry(i)); err != nil {
				t.Fatal(err)
			}
		}
		_ = l.Close()
	}
	f, _ := os.Open(p)
	defer func() { _ = f.Close() }()
	if err := Verify(f); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if bytes.Count(b, []byte("\n")) != 5 {
		t.Fatal("esperava 5 linhas")
	}
}

func TestOpenRejectsPartialTail(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.jsonl")
	_ = os.WriteFile(p, []byte(`{"time":"x","decision":"d","prev_hash":"0`), 0o600)
	if _, err := Open(p); err == nil {
		t.Fatal("esperava erro")
	}
}

type failingWriter struct {
	fail bool
	buf  bytes.Buffer
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.fail {
		return 0, errors.New("disco cheio")
	}
	return w.buf.Write(p)
}

func TestFailedWriteDoesNotAdvanceChain(t *testing.T) {
	w := &failingWriter{}
	l := New(w)
	_ = l.Append(entry(0))
	w.fail = true
	if err := l.Append(entry(1)); err == nil {
		t.Fatal("esperava erro")
	}
	w.fail = false
	_ = l.Append(entry(2))
	if err := Verify(&w.buf); err != nil {
		t.Fatal(err)
	}
}

func TestNoBodyFieldsAndOmitEmpty(t *testing.T) {
	var buf bytes.Buffer
	_ = New(&buf).Append(Entry{Time: time.Unix(0, 0), Decision: "rejected:schema", BodySHA256: "ab"})
	s := buf.String()
	for _, k := range []string{`"trace_id"`, `"event_id"`, `"workflow"`} {
		if strings.Contains(s, k) {
			t.Fatalf("campo vazio presente: %s", k)
		}
	}
	for _, k := range []string{`"time":"1970-01-01T00:00:00Z"`, `"decision":"rejected:schema"`, `"body_sha256":"ab"`, `"prev_hash":"` + strings.Repeat("0", 64) + `"`} {
		if !strings.Contains(s, k) {
			t.Fatalf("faltou %s em %s", k, s)
		}
	}
}

type shortWriter struct{ buf bytes.Buffer }

func (w *shortWriter) Write(p []byte) (int, error) {
	w.buf.Write(p[:10])
	return 10, errors.New("disco cheio")
}

func TestShortWriteBreaksLog(t *testing.T) {
	w := &shortWriter{}
	l := New(w)
	if err := l.Append(entry(0)); err == nil {
		t.Fatal("esperava erro")
	}
	before := w.buf.String()
	if err := l.Append(entry(1)); err == nil || !strings.Contains(err.Error(), "interrompido") {
		t.Fatalf("err = %v", err)
	}
	if w.buf.String() != before || len(before) != 10 {
		t.Fatalf("buffer mudou: %q", w.buf.String())
	}
}

// writerN devolve n bytes escritos junto com o erro, para fixar a fronteira de n > 0.
type writerN struct{ n int }

func (w writerN) Write([]byte) (int, error) { return w.n, errors.New("disco cheio") }

func TestWriteErrorBreaksOnlyWhenBytesWritten(t *testing.T) {
	for n, quebra := range map[int]bool{0: false, 1: true} {
		l := New(writerN{n})
		_ = l.Append(entry(0))
		if l.broken != quebra {
			t.Errorf("n=%d: broken = %v, queria %v", n, l.broken, quebra)
		}
	}
}

func TestOpenChainFromTail(t *testing.T) {
	casos := map[string]struct {
		conteudo string
		prev     string
	}{
		"só uma quebra de linha":  {"\n", hashOf(nil)},
		"linha única com ruído":   {"\nabc\n", hashOf([]byte("abc"))},
		"última de várias linhas": {"x\ny\nabc\n", hashOf([]byte("abc"))},
		"arquivo vazio":           {"", zeroHash},
	}
	for nome, c := range casos {
		p := filepath.Join(t.TempDir(), "a.jsonl")
		if err := os.WriteFile(p, []byte(c.conteudo), 0o600); err != nil {
			t.Fatal(err)
		}
		l, err := Open(p)
		if err != nil {
			t.Fatalf("%s: %v", nome, err)
		}
		if l.prev != c.prev {
			t.Errorf("%s: prev = %s", nome, l.prev)
		}
		_ = l.Close()
	}
}

func TestClose(t *testing.T) {
	if err := New(&bytes.Buffer{}).Close(); err != nil {
		t.Errorf("Close sem arquivo = %v", err)
	}
	l, err := Open(filepath.Join(t.TempDir(), "a.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("primeiro Close = %v", err)
	}
	if err := l.Close(); err == nil {
		t.Error("segundo Close devia falhar: o arquivo precisa ter sido fechado")
	}
}

func TestVerifyRejectsOneByteTail(t *testing.T) {
	if err := Verify(strings.NewReader("x")); err == nil || !strings.Contains(err.Error(), "incompleta") {
		t.Errorf("err = %v", err)
	}
}
