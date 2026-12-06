package verify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"
	"time"
)

var (
	agora   = time.Unix(1_800_000_000, 0)
	segredo = []byte("segredo-sintetico")
	corpo   = []byte(`{"alerta":"x"}`)
)

func assina(ts string, body []byte) string {
	m := hmac.New(sha256.New, segredo)
	if ts != "" {
		m.Write([]byte(ts + ":"))
	}
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func unix(d time.Duration) string { return strconv.FormatInt(agora.Add(d).Unix(), 10) }

func TestCheck(t *testing.T) {
	ts := unix(0)
	cfg := Config{Secret: segredo, RequireTimestamp: true, Window: 5 * time.Minute, Now: func() time.Time { return agora }}
	semTS := cfg
	semTS.RequireTimestamp = false

	casos := []struct {
		nome     string
		cfg      Config
		ts, sig  string
		body     []byte
		esperado error
	}{
		{"ok com timestamp", cfg, ts, assina(ts, corpo), corpo, nil},
		{"ok prefixo sha256=", cfg, ts, "sha256=" + assina(ts, corpo), corpo, nil},
		{"corpo adulterado", cfg, ts, assina(ts, corpo), []byte(`{"alerta":"y"}`), ErrBadSignature},
		{"passado 6min", cfg, unix(-6 * time.Minute), assina(unix(-6*time.Minute), corpo), corpo, ErrStale},
		{"futuro 6min", cfg, unix(6 * time.Minute), assina(unix(6*time.Minute), corpo), corpo, ErrStale},
		{"futuro distante", cfg, "99999999999", assina("99999999999", corpo), corpo, ErrStale},
		{"passado distante", cfg, "-99999999999", assina("-99999999999", corpo), corpo, ErrStale},
		{"extremo int64", cfg, "-9223372036854775808", assina("-9223372036854775808", corpo), corpo, ErrStale},
		{"borda passado 5min", cfg, unix(-5 * time.Minute), assina(unix(-5*time.Minute), corpo), corpo, nil},
		{"borda futuro 5min", cfg, unix(5 * time.Minute), assina(unix(5*time.Minute), corpo), corpo, nil},
		{"um segundo além, passado", cfg, unix(-5*time.Minute - time.Second), assina(unix(-5*time.Minute-time.Second), corpo), corpo, ErrStale},
		{"um segundo além, futuro", cfg, unix(5*time.Minute + time.Second), assina(unix(5*time.Minute+time.Second), corpo), corpo, ErrStale},
		{"exige timestamp e falta", cfg, "", assina("", corpo), corpo, ErrStale},
		{"timestamp nao numerico", cfg, "abc", assina("abc", corpo), corpo, ErrStale},
		{"sem timestamp, hmac do corpo", semTS, "", assina("", corpo), corpo, nil},
		{"assinatura nao hex", cfg, ts, "zzzz", corpo, ErrBadSignature},
		{"assinatura vazia", cfg, ts, "", corpo, ErrBadSignature},
	}
	for _, c := range casos {
		t.Run(c.nome, func(t *testing.T) {
			if err := Check(c.cfg, c.ts, c.sig, c.body); !errors.Is(err, c.esperado) {
				t.Fatalf("obtido %v, esperado %v", err, c.esperado)
			}
		})
	}
}

func TestCheckSegredoVazio(t *testing.T) {
	for nome, sec := range map[string][]byte{"nil": nil, "vazio": {}} {
		t.Run(nome, func(t *testing.T) {
			m := hmac.New(sha256.New, nil)
			m.Write(corpo)
			sig := hex.EncodeToString(m.Sum(nil))
			cfg := Config{Secret: sec, Window: 5 * time.Minute, Now: func() time.Time { return agora }}
			if err := Check(cfg, "", sig, corpo); !errors.Is(err, ErrBadSignature) {
				t.Fatalf("obtido %v, esperado ErrBadSignature", err)
			}
		})
	}
}
