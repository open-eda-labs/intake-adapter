// Comando burst dispara a rajada do ADR-0009 contra um adapter de verdade e
// imprime o resultado em JSON. Falhas do Argo não são injetadas daqui: só o
// teste em processo (tests/burst_test.go) as injeta pelo Fake.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/burstgen"
)

func main() {
	var c burstgen.Config
	var secret string
	flag.StringVar(&c.URL, "url", "http://localhost:8080/v1/grafana", "endpoint do adapter")
	// padrão pelo ambiente: segredo em flag aparece na lista de processos
	flag.StringVar(&secret, "secret", os.Getenv("INTAKE_SECRET"), "segredo HMAC (padrão: $INTAKE_SECRET)")
	flag.IntVar(&c.N, "n", 500, "entregas agendadas")
	flag.DurationVar(&c.Duration, "duration", 10*time.Second, "janela em que as entregas se espalham")
	flag.Float64Var(&c.Dup, "dup", 0.20, "fração de duplicatas exatas")
	flag.Float64Var(&c.Redeliver, "redeliver", 0.05, "fração reenviada depois da primeira resposta")
	flag.IntVar(&c.Batch, "batch", 1, "alertas por POST")
	flag.Parse()
	if secret == "" {
		fmt.Fprintln(os.Stderr, "burst: segredo vazio; use -secret ou INTAKE_SECRET")
		os.Exit(2)
	}
	c.Secret = []byte(secret)
	c.Seed = time.Now().UnixNano()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	res, err := burstgen.Run(ctx, c)
	if err != nil {
		fmt.Fprintln(os.Stderr, "burst:", err)
		os.Exit(1)
	}
	res.Note = "lost e duplicate_workflows exigem a auditoria e os Workflows do cluster; o cliente sozinho não os calcula"
	_ = json.NewEncoder(os.Stdout).Encode(res)
	if res.Failed > 0 {
		os.Exit(1)
	}
}
