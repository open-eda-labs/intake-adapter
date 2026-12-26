// Pacote ghpoll consulta a API do GitHub atrás de execuções de CI que falharam (ADR-0023, gatilho aceito)
// e as entrega como eventos `ci.failed` ao mesmo caminho do webhook. Sem porta pública: só saída HTTPS.
package ghpoll

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/open-eda-labs/intake-adapter/internal/normalize"
)

const (
	// Interval é o "a cada poucos minutos" do ADR-0023: 12 consultas por hora e repositório cabem no limite da API.
	Interval = 5 * time.Minute
	// Lookback é a janela de `created`: falha mais antiga que isso não dispara o agente.
	// shortcut: re-run de execução criada antes da janela fica de fora; subir para filtrar por run_started_at se aparecer no lab
	Lookback = time.Hour
	// maxBody limita a resposta lida: 100 execuções ficam bem abaixo disso.
	maxBody = 4 << 20
)

type Poller struct {
	API    string // base da API, https://api.github.com
	Token  string // só leitura (actions:read)
	Repos  []string
	Client *http.Client
	Kill   func() bool
	// Ingest é o caminho do webhook (server.Ingest com a rota do ci-fix); devolve a decisão de cada evento.
	Ingest func(context.Context, []normalize.Alert) []string
	Now    func() time.Time
	Logger *slog.Logger
	// seen guarda os eventos já aceitos (ou duplicados) na janela, para não gastar teto nem auditoria a cada consulta.
	seen map[string]time.Time
}

// Run consulta já e depois a cada `every`, até ctx acabar.
func (p *Poller) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		p.Once(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once faz uma rodada de consultas, um repositório por vez; falha num repositório não para os outros.
func (p *Poller) Once(ctx context.Context) {
	if p.Kill() {
		p.Logger.Info("poller do GitHub parado pelo kill switch")
		return
	}
	now := p.Now()
	if p.seen == nil {
		p.seen = map[string]time.Time{}
	}
	for id, at := range p.seen {
		if now.Sub(at) > Lookback {
			delete(p.seen, id)
		}
	}
	for _, repo := range p.Repos {
		p.repo(ctx, repo, now)
	}
}

func (p *Poller) repo(ctx context.Context, repo string, now time.Time) {
	fresh := p.unseen(p.fetch(ctx, repo, now))
	if len(fresh) == 0 {
		return
	}
	for i, d := range p.Ingest(ctx, fresh) {
		if d == "accepted" || d == "duplicate" {
			p.seen[fresh[i].ID] = now
		}
	}
}

// fetch consulta e normaliza; erro e execução reprovada pelo contrato só vão ao log.
func (p *Poller) fetch(ctx context.Context, repo string, now time.Time) []normalize.Alert {
	body, err := p.list(ctx, repo, now)
	if err != nil {
		p.Logger.Error("consulta ao GitHub falhou", "repository", repo, "error", err.Error())
		return nil
	}
	alerts, invalid, err := normalize.FromGitHubRuns(body, normalize.Options{Now: p.Now, Traceparent: normalize.NewTraceparent})
	if err != nil {
		p.Logger.Error("lista ilegível do GitHub", "repository", repo)
		return nil
	}
	if invalid > 0 {
		p.Logger.Warn("execuções reprovadas pelo contrato", "repository", repo, "invalid", invalid)
	}
	return alerts
}

func (p *Poller) unseen(alerts []normalize.Alert) []normalize.Alert {
	var out []normalize.Alert
	for _, a := range alerts {
		if _, ok := p.seen[a.ID]; !ok {
			out = append(out, a)
		}
	}
	return out
}

// list lê uma página de execuções que falharam; o erro cita só o status, nunca o corpo.
// shortcut: uma página de 100 basta na janela de 1 h dos repositórios do lab; paginar se algum passar disso
func (p *Poller) list(ctx context.Context, repo string, now time.Time) ([]byte, error) {
	q := url.Values{"status": {"failure"}, "per_page": {"100"}, "created": {">=" + now.Add(-Lookback).UTC().Format(time.RFC3339)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.API+"/repos/"+repo+"/actions/runs?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+p.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxBody))
}
