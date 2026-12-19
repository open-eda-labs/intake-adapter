// Comando burst dispara a rajada do ADR-0009 contra um adapter de verdade e
// imprime o resultado em JSON. Falhas do Argo não são injetadas daqui: só o
// teste em processo (tests/burst_test.go) as injeta pelo Fake.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/burstgen"
)

// newFlags monta as flags sem segredo no padrão: PrintDefaults imprime padrões
// não vazios, e -h exporia o $INTAKE_SECRET.
func newFlags(c *burstgen.Config, secret *string) *flag.FlagSet {
	fs := flag.NewFlagSet("burst", flag.ContinueOnError)
	fs.StringVar(&c.URL, "url", "http://localhost:8080/v1/grafana", "endpoint do adapter")
	// segredo em flag aparece na lista de processos: prefira $INTAKE_SECRET
	fs.StringVar(secret, "secret", "", "segredo HMAC (vazio: usa $INTAKE_SECRET)")
	fs.IntVar(&c.N, "n", 500, "entregas agendadas")
	fs.DurationVar(&c.Duration, "duration", 10*time.Second, "janela em que as entregas se espalham")
	fs.Float64Var(&c.Dup, "dup", 0.20, "fração de duplicatas exatas")
	fs.Float64Var(&c.Redeliver, "redeliver", 0.05, "fração reenviada depois da primeira resposta")
	fs.IntVar(&c.Batch, "batch", 1, "alertas por POST")
	return fs
}

func main() {
	os.Exit(run(os.Args, os.Getenv, os.Stdout, os.Stderr))
}

// run é o burst inteiro, com args (incluindo o nome do programa), ambiente e
// saídas injetados; devolve o código de saída: 0 sem falhas, 1 com falhas ou
// erro da rajada, 2 para uso errado.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	var c burstgen.Config
	var secret string
	fs := newFlags(&c, &secret)
	fs.SetOutput(stderr)
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if secret == "" {
		secret = getenv("INTAKE_SECRET")
	}
	if secret == "" {
		_, _ = fmt.Fprintln(stderr, "burst: segredo vazio; use -secret ou INTAKE_SECRET")
		return 2
	}
	c.Secret = []byte(secret)
	c.Seed = time.Now().UnixNano()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	res, err := burstgen.Run(ctx, c)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "burst:", err)
		return 1
	}
	res.Note = "lost e duplicate_workflows exigem a auditoria e os Workflows do cluster; o cliente sozinho não os calcula"
	_ = json.NewEncoder(stdout).Encode(res)
	if res.Failed > 0 {
		return 1
	}
	return 0
}
