package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// ErrAlreadyExists indica que já há Workflow com o nome: é a duplicata, não falha.
var ErrAlreadyExists = errors.New("dispatch: workflow já existe")

type Dispatcher interface {
	Submit(ctx context.Context, name string, params map[string]string) error
}

// Name deriva o nome do Workflow de source e id; o "\x00" impede que
// ("a","bc") e ("ab","c") colidam. O prefixo diz qual agente roda (triage, ci-fix):
// com 40 hex, cabe no limite de 63 do Kubernetes para prefixo de até 22 caracteres.
func Name(prefix, source, id string) string {
	sum := sha256.Sum256([]byte(source + "\x00" + id))
	return prefix + "-" + hex.EncodeToString(sum[:])[:40]
}
