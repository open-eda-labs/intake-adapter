package limits

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSemaphore(t *testing.T) {
	s := NewSemaphore(2)
	first, second := s.TryAcquire(), s.TryAcquire()
	if !first || !second {
		t.Fatal("dois primeiros deviam passar")
	}
	if s.TryAcquire() {
		t.Fatal("terceiro devia falhar")
	}
	s.Release()
	if !s.TryAcquire() {
		t.Fatal("devia passar após Release")
	}
}

func TestSemaphoreReleaseSolto(t *testing.T) {
	s := NewSemaphore(1)
	s.Release()
	s.Release()
	if !s.TryAcquire() {
		t.Fatal("devia passar")
	}
	if s.TryAcquire() {
		t.Fatal("Release solto não pode aumentar a capacidade")
	}
}

func TestSemaphoreConcorrente(t *testing.T) {
	s := NewSemaphore(10)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if s.TryAcquire() {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 10 {
		t.Fatalf("passaram %d, esperado 10", ok.Load())
	}
}

func TestDailyCap(t *testing.T) {
	now := time.Date(2026, 12, 6, 23, 0, 0, 0, time.UTC)
	c := NewDailyCap(3, func() time.Time { return now })
	for i := 0; i < 3; i++ {
		if !c.Allow() {
			t.Fatalf("Allow %d devia passar", i)
		}
	}
	if c.Allow() {
		t.Fatal("4ª devia negar")
	}
	if c.Allow() {
		t.Fatal("negar não consome nem libera")
	}
	now = now.Add(2 * time.Hour)
	if !c.Allow() {
		t.Fatal("dia seguinte devia liberar")
	}
}

func TestDailyCapDiaUTC(t *testing.T) {
	// 23:30 em UTC-3 já é dia seguinte em UTC
	loc := time.FixedZone("x", -3*3600)
	now := time.Date(2026, 12, 6, 20, 30, 0, 0, loc)
	c := NewDailyCap(1, func() time.Time { return now })
	c.Allow()
	now = time.Date(2026, 12, 6, 21, 30, 0, 0, loc) // 00:30 UTC do dia 7
	if !c.Allow() {
		t.Fatal("virada deve ser em UTC")
	}
}

func TestDailyCapConcorrente(t *testing.T) {
	c := NewDailyCap(50, time.Now)
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c.Allow() {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 50 {
		t.Fatalf("passaram %d, esperado 50", ok.Load())
	}
}

func TestKillSwitch(t *testing.T) {
	p := filepath.Join(t.TempDir(), "kill")
	k := KillSwitch(p)
	if k() {
		t.Fatal("sem arquivo devia ser falso")
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !k() {
		t.Fatal("com arquivo devia ser verdadeiro")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if k() {
		t.Fatal("removido devia voltar a falso")
	}
}
