package burstgen

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// N pequeno com dup alto arredondava os corpos únicos para zero e dava pânico.
func TestRunSmallNHighDupDoesNotPanic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	defer srv.Close()
	for _, c := range []Config{
		{N: 1, Dup: 0.5},
		{N: 1, Dup: 0.9},
		{N: 3, Dup: 0.9},
	} {
		c.URL, c.Secret, c.Batch, c.Duration, c.Seed = srv.URL, []byte("s"), 1, 10*time.Millisecond, 1
		res, err := Run(context.Background(), c)
		if err != nil {
			t.Fatalf("N=%d dup=%v: %v", c.N, c.Dup, err)
		}
		if res.Sent < c.N || len(res.IDs) < 1 {
			t.Errorf("N=%d dup=%v: sent=%d ids=%d", c.N, c.Dup, res.Sent, len(res.IDs))
		}
	}
}
