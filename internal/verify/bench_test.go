package verify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"testing"
	"time"
)

func BenchmarkCheck(b *testing.B) {
	now := time.Date(2026, 11, 14, 14, 20, 5, 0, time.UTC)
	cfg := Config{Secret: []byte("segredo"), RequireTimestamp: true, Window: 5 * time.Minute, Now: func() time.Time { return now }}
	body := make([]byte, 2048)
	ts := strconv.FormatInt(now.Unix(), 10)
	m := hmac.New(sha256.New, cfg.Secret)
	m.Write([]byte(ts + ":"))
	m.Write(body)
	sig := "sha256=" + hex.EncodeToString(m.Sum(nil))
	b.ReportAllocs()
	for b.Loop() {
		if err := Check(cfg, ts, sig, body); err != nil {
			b.Fatal(err)
		}
	}
}
