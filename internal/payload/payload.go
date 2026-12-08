// Package payload guarda o corpo bruto do alerta fora do evento (D-22).
package payload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

// Store grava o corpo bruto sob a chave. Repetir a mesma chave com o mesmo
// conteúdo não é erro: a chave é o sha256 do corpo, então é idempotente.
type Store interface {
	Put(ctx context.Context, key string, body []byte) error
}

// Key deriva a chave só do corpo e do dia em UTC, para a mesma entrega
// reenviada cair no mesmo objeto.
func Key(now time.Time, body []byte) string {
	sum := sha256.Sum256(body)
	return "grafana/" + now.UTC().Format("2006-01-02") + "/" + hex.EncodeToString(sum[:]) + ".json"
}

// EventKey é a chave do evento normalizado: o sha256 do id, um objeto por alerta.
func EventKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "events/" + hex.EncodeToString(sum[:]) + ".json"
}

func DataRef(bucket, key string) string { return "s3://" + bucket + "/" + key }

// Memory é o Store dos testes.
type Memory struct {
	mu       sync.Mutex
	failNext int
	objs     map[string][]byte
}

func NewMemory() *Memory { return &Memory{objs: map[string][]byte{}} }

// FailNext faz os próximos n Put falharem sem gravar nada.
func (m *Memory) FailNext(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failNext = n
}

func (m *Memory) Put(_ context.Context, key string, body []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failNext > 0 {
		m.failNext--
		return errors.New("injected")
	}
	m.objs[key] = append([]byte(nil), body...)
	return nil
}

func (m *Memory) Get(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[key]
	return append([]byte(nil), b...), ok
}
