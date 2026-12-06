package dispatch

import (
	"context"
	"errors"
	"maps"
	"math/rand"
	"slices"
	"sync"
)

// Fake imita o Argo em memória: nome repetido dá ErrAlreadyExists e falhas
// podem ser injetadas por taxa ou de forma determinística (FailNext).
type Fake struct {
	mu       sync.Mutex
	rnd      *rand.Rand
	failRate float64
	failNext int
	names    []string
	params   map[string]map[string]string
}

func NewFake(failRate float64, seed int64) *Fake {
	return &Fake{rnd: rand.New(rand.NewSource(seed)), failRate: failRate, params: map[string]map[string]string{}}
}

// FailNext faz os próximos n Submit falharem, antes de qualquer sorteio.
func (f *Fake) FailNext(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext = n
}

func (f *Fake) Submit(_ context.Context, name string, params map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failNext > 0 {
		f.failNext--
		return errors.New("injected")
	}
	if f.failRate > 0 && f.rnd.Float64() < f.failRate {
		return errors.New("injected")
	}
	if _, ok := f.params[name]; ok {
		return ErrAlreadyExists
	}
	f.names = append(f.names, name)
	f.params[name] = maps.Clone(params)
	if f.params[name] == nil {
		f.params[name] = map[string]string{}
	}
	return nil
}

// Names devolve os nomes aceitos, na ordem de chegada.
func (f *Fake) Names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.names)
}

// Params devolve os parâmetros do Submit aceito com esse nome, ou nil.
func (f *Fake) Params(name string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.params[name])
}
