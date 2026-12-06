// Package limits reúne os freios do adapter: concorrência, teto diário e kill switch.
package limits

import (
	"os"
	"sync"
	"time"
)

// Semaphore limita alertas em processamento; TryAcquire nunca bloqueia.
type Semaphore struct{ ch chan struct{} }

func NewSemaphore(n int) *Semaphore { return &Semaphore{ch: make(chan struct{}, n)} }

func (s *Semaphore) TryAcquire() bool {
	select {
	case s.ch <- struct{}{}:
		return true
	default:
		return false
	}
}

// Release sem Acquire correspondente é ignorado, para o contador nunca ficar negativo.
func (s *Semaphore) Release() {
	select {
	case <-s.ch:
	default:
	}
}

// DailyCap limita workflows por dia UTC.
// shortcut: contador em memória, zera ao reiniciar; uma réplica só, subir para estado compartilhado se houver mais de uma
type DailyCap struct {
	mu   sync.Mutex
	max  int
	now  func() time.Time
	day  string
	used int
}

func NewDailyCap(max int, now func() time.Time) *DailyCap {
	return &DailyCap{max: max, now: now}
}

// Allow consome uma unidade só quando devolve true.
func (c *DailyCap) Allow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d := c.now().UTC().Format(time.DateOnly); d != c.day {
		c.day, c.used = d, 0
	}
	if c.used >= c.max {
		return false
	}
	c.used++
	return true
}

// KillSwitch confere o arquivo a cada chamada. Só um Stat bem-sucedido liga:
// qualquer outro erro conta como desligado, para falhar rumo a processar eventos.
func KillSwitch(path string) func() bool {
	return func() bool {
		_, err := os.Stat(path)
		return err == nil
	}
}
