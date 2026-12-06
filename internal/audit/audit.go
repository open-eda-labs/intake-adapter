// Package audit grava uma linha JSON por decisão, encadeada por hash (D-12).
// A linha só carrega os campos de Entry: nunca o corpo nem texto do alerta.
package audit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

var zeroHash = strings.Repeat("0", 64)

type Entry struct {
	Time                                             time.Time
	TraceID, EventID, Decision, Workflow, BodySHA256 string
}

type line struct {
	Time       string `json:"time"`
	TraceID    string `json:"trace_id,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	Decision   string `json:"decision"`
	Workflow   string `json:"workflow,omitempty"`
	BodySHA256 string `json:"body_sha256,omitempty"`
	PrevHash   string `json:"prev_hash"`
}

type Log struct {
	mu     sync.Mutex
	w      io.Writer
	f      *os.File // só quando aberto por Open
	prev   string
	broken bool // escrita parcial deixou meia linha no arquivo
}

// New começa uma cadeia nova em w.
func New(w io.Writer) *Log { return &Log{w: w, prev: zeroHash} }

// Open abre path para append e continua a cadeia do último hash do arquivo.
func Open(path string) (*Log, error) {
	// shortcut: lê o arquivo inteiro na partida; subir para ler só o fim se o log crescer demais
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	prev := zeroHash
	if len(data) > 0 {
		// cauda parcial: continuar bifurcaria a cadeia em silêncio
		if data[len(data)-1] != '\n' {
			return nil, fmt.Errorf("audit: %s termina em linha incompleta", path)
		}
		last := data[:len(data)-1]
		if i := bytes.LastIndexByte(last, '\n'); i >= 0 {
			last = last[i+1:]
		}
		prev = hashOf(last)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &Log{w: f, f: f, prev: prev}, nil
}

func (l *Log) Close() error {
	if l.f == nil {
		return nil
	}
	return l.f.Close()
}

func hashOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Append escreve a linha numa única chamada Write. Se a escrita falhar, a cadeia
// não avança, e a próxima linha encadeia na última realmente gravada. Escrita
// parcial (n>0 com erro) deixa meia linha: o log fica quebrado até reiniciar, e
// então Open rejeita a cauda parcial.
// shortcut: sem fsync; uma queda do nó pode perder a última linha, subir para fsync por linha se o relatório de P3 exigir
func (l *Log) Append(e Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.broken {
		return errors.New("audit: log interrompido por escrita parcial")
	}
	b, err := json.Marshal(line{
		Time: e.Time.UTC().Format(time.RFC3339Nano), TraceID: e.TraceID, EventID: e.EventID,
		Decision: e.Decision, Workflow: e.Workflow, BodySHA256: e.BodySHA256, PrevHash: l.prev,
	})
	if err != nil {
		return err
	}
	if n, err := l.w.Write(append(b, '\n')); err != nil {
		if n > 0 {
			l.broken = true
		}
		return err
	}
	l.prev = hashOf(b)
	return nil
}

// Verify refaz cada elo. Adulterar a linha N aparece como quebra na N+1, pois é
// ela que guarda o hash da N; só a última linha não tem quem a confirme.
func Verify(r io.Reader) error {
	br := bufio.NewReader(r)
	want := zeroHash
	for n := 1; ; n++ {
		b, err := br.ReadBytes('\n')
		if err == io.EOF {
			if len(b) > 0 {
				return fmt.Errorf("audit: linha %d incompleta", n)
			}
			return nil
		}
		if err != nil {
			return err
		}
		b = b[:len(b)-1]
		var l line
		if json.Unmarshal(b, &l) != nil {
			return fmt.Errorf("audit: linha %d não é JSON válido", n)
		}
		if l.PrevHash != want {
			return fmt.Errorf("audit: cadeia quebrada na linha %d", n)
		}
		want = hashOf(b)
	}
}
