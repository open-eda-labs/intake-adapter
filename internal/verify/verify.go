// Package verify valida a assinatura HMAC-SHA256 e a janela de timestamp
// dos webhooks recebidos.
package verify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

var (
	ErrBadSignature = errors.New("assinatura inválida")
	ErrStale        = errors.New("timestamp ausente, inválido ou fora da janela")
)

type Config struct {
	Secret           []byte
	RequireTimestamp bool
	Window           time.Duration
	Now              func() time.Time
}

// Check falha fechado: qualquer entrada malformada é erro, nunca aprovação.
func Check(cfg Config, tsHeader, sigHeader string, body []byte) error {
	// Segredo vazio é chave pública: aceitaria qualquer requisição forjada.
	if len(cfg.Secret) == 0 {
		return ErrBadSignature
	}
	m := hmac.New(sha256.New, cfg.Secret)
	if cfg.RequireTimestamp {
		sec, err := strconv.ParseInt(tsHeader, 10, 64)
		if err != nil {
			return ErrStale
		}
		now := time.Now
		if cfg.Now != nil {
			now = cfg.Now
		}
		// em segundos inteiros: Duration satura perto de 292 anos e deixaria passar ts absurdo
		d := now().Unix() - sec
		d = max(d, -d)                                  // módulo
		if d < 0 || d > int64(cfg.Window/time.Second) { // d < 0: -MinInt64 estoura
			return ErrStale
		}
		// ts entra no MAC como veio no header, para quem assina e quem confere coincidirem.
		m.Write([]byte(tsHeader + ":"))
	}
	m.Write(body)

	got, err := hex.DecodeString(strings.TrimPrefix(sigHeader, "sha256="))
	if err != nil || !hmac.Equal(got, m.Sum(nil)) {
		return ErrBadSignature
	}
	return nil
}
