// Package server recebe o webhook do Grafana e costura verificação,
// normalização, payload, limites, despacho e auditoria. Ingest abre o mesmo
// caminho, depois da normalização, para o poller do GitHub (ADR-0023).
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/open-eda-labs/intake-adapter/internal/audit"
	"github.com/open-eda-labs/intake-adapter/internal/dispatch"
	"github.com/open-eda-labs/intake-adapter/internal/limits"
	"github.com/open-eda-labs/intake-adapter/internal/normalize"
	"github.com/open-eda-labs/intake-adapter/internal/payload"
	"github.com/open-eda-labs/intake-adapter/internal/verify"
)

type Deps struct {
	Verify              verify.Config
	SigHeader, TsHeader string
	MaxBody             int64
	Instance, Bucket    string
	Dispatcher          dispatch.Dispatcher
	Store               payload.Store
	Sem                 *limits.Semaphore
	Cap                 *limits.DailyCap
	Kill                func() bool
	Audit               *audit.Log
	Now                 func() time.Time
	Logger              *slog.Logger  // nil descarta
	CallTimeout         time.Duration // limite de cada Store.Put e Dispatcher.Submit; zero usa callTimeout
}

// callTimeout limita cada chamada externa para um MinIO ou Argo pendurado não prender o semáforo.
const callTimeout = 10 * time.Second

type server struct{ Deps }

// Server é o handler HTTP do webhook mais o Ingest das outras fontes.
type Server struct {
	http.Handler
	s *server
}

// Route diz para onde vai um evento: o despachante (um WorkflowTemplate) e o prefixo do nome do Workflow.
type Route struct {
	Dispatcher dispatch.Dispatcher
	Prefix     string
}

func New(d Deps) *Server {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Kill == nil {
		d.Kill = func() bool { return false }
	}
	if d.CallTimeout <= 0 {
		d.CallTimeout = callTimeout
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	s := &server{d}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/grafana", s.grafana)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return &Server{Handler: mux, s: s}
}

// Ingest passa eventos já normalizados pelo caminho do webhook: auditoria do recebimento,
// evento no MinIO, limites, despacho na rota e auditoria da decisão. Não há corpo bruto a
// guardar: o dataref do evento aponta para a origem. Devolve a decisão de cada evento, na
// ordem, ou nil se a auditoria ou a gravação falharem antes do despacho.
func (s *Server) Ingest(ctx context.Context, alerts []normalize.Alert, r Route) []string {
	if len(alerts) == 0 {
		return nil
	}
	q := &request{s: s.s, now: s.s.Now()}
	items, ok := q.received(alerts, r.Prefix)
	if !ok || !q.store(ctx, items, "", nil) {
		return nil
	}
	return q.dispatchAll(ctx, items, r.Dispatcher)
}

// request guarda o que toda linha de auditoria de uma entrega compartilha.
type request struct {
	s           *server
	now         time.Time
	sum         string
	auditFailed bool
}

// record audita e loga só a decisão e ids: nunca corpo, cabeçalhos nem texto do alerta.
func (q *request) record(e audit.Entry) {
	e.Time, e.BodySHA256 = q.now, q.sum
	q.s.Logger.Info("decisão", "decision", e.Decision, "event_id", e.EventID)
	if q.s.Audit.Append(e) == nil {
		return
	}
	q.auditFailed = true
	q.s.Logger.Error("auditoria falhou", "decision", e.Decision, "event_id", e.EventID)
	// melhor esforço: se a falha foi passageira, a cadeia mostra o buraco
	_ = q.s.Audit.Append(audit.Entry{Time: q.now, EventID: e.EventID, Decision: "error:audit", BodySHA256: q.sum})
}

func (q *request) reply(w http.ResponseWriter, code int) {
	if q.auditFailed {
		code = http.StatusInternalServerError
	}
	q.s.Logger.Info("resposta", "status", code)
	w.WriteHeader(code)
}

type item struct {
	a             normalize.Alert
	tp, ref, name string
}

func (s *server) grafana(w http.ResponseWriter, r *http.Request) {
	q := &request{s: s, now: s.Now()}
	// lido antes do kill switch para a linha dele já levar o hash do corpo
	body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, s.MaxBody))
	if readErr == nil {
		sum := sha256.Sum256(body)
		q.sum = hex.EncodeToString(sum[:])
	}
	if decision, code := s.gate(r, body, readErr); decision != "" {
		q.record(audit.Entry{Decision: decision})
		q.reply(w, code)
		return
	}
	key := payload.Key(q.now, body)
	ref := payload.DataRef(s.Bucket, key)
	alerts, err := normalize.FromGrafana(body, normalize.Options{
		Instance: s.Instance, DataRef: ref,
		Now: func() time.Time { return q.now }, Traceparent: normalize.NewTraceparent,
	})
	if err != nil {
		q.record(audit.Entry{Decision: "rejected:schema"})
		q.reply(w, http.StatusBadRequest)
		return
	}
	items, ok := q.received(alerts, "triage")
	if !ok {
		q.reply(w, http.StatusInternalServerError)
		return
	}
	if !q.store(r.Context(), items, key, body) {
		q.reply(w, http.StatusBadGateway)
		return
	}
	q.reply(w, batchCode(q.dispatchAll(r.Context(), items, s.Dispatcher)))
}

// gate decide se o corpo já barra a entrega, antes de normalizar: devolve a
// decisão e o código HTTP, ou "" se pode seguir. A ordem importa: o kill switch
// vem antes de qualquer validação do corpo, e a assinatura antes do schema.
func (s *server) gate(r *http.Request, body []byte, readErr error) (decision string, code int) {
	// 200 e não erro: o Grafana não entra em tempestade de retries com o sistema desligado de propósito
	if s.Kill() {
		return "dropped:kill_switch", http.StatusOK
	}
	var tooBig *http.MaxBytesError
	if errors.As(readErr, &tooBig) {
		return "rejected:size", http.StatusRequestEntityTooLarge
	}
	if readErr != nil { // corpo interrompido no meio: não há o que validar
		return "rejected:schema", http.StatusBadRequest
	}
	if verify.Check(s.Verify, r.Header.Get(s.TsHeader), r.Header.Get(s.SigHeader), body) != nil {
		return "rejected:auth", http.StatusUnauthorized
	}
	return // zero valores: "" na decisão deixa a entrega seguir
}

// received audita o lote inteiro antes de qualquer efeito: sem essa linha, nada
// acontece. Devolve false se a auditoria falhar.
func (q *request) received(alerts []normalize.Alert, prefix string) ([]item, bool) {
	items := make([]item, len(alerts))
	for i, a := range alerts {
		tp, ref := envelopeOf(a.Doc)
		it := item{a: a, tp: tp, ref: ref, name: dispatch.Name(prefix, a.Source, a.ID)}
		items[i] = it
		q.record(it.entry("received"))
		if q.auditFailed {
			return nil, false
		}
	}
	return items, true
}

// store grava o corpo bruto (se key não é vazia) e, por alerta, o evento normalizado
// antes do despacho: Workflow nenhum nasce apontando para dataref ou event-ref
// inexistente. Devolve false, com error:store de cada alerta, se algum Put falhar.
func (q *request) store(ctx context.Context, items []item, key string, body []byte) bool {
	var err error
	if key != "" {
		err = q.put(ctx, key, body)
	}
	for i := 0; err == nil && i < len(items); i++ {
		err = q.put(ctx, payload.EventKey(items[i].a.ID), items[i].a.Doc)
	}
	if err == nil {
		return true
	}
	// só o código, nunca a mensagem: ela pode citar endpoint, chave ou texto do emissor
	q.s.Logger.Error("payload não gravado", "event_ids", eventIDs(items), "code", errCode(err))
	for _, it := range items {
		q.record(it.entry("error:store"))
	}
	return false
}

// put é um Store.Put com o limite de tempo de cada chamada externa.
func (q *request) put(ctx context.Context, key string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, q.s.CallTimeout)
	defer cancel()
	return q.s.Store.Put(ctx, key, body)
}

// dispatchAll despacha cada alerta, audita a decisão e devolve as decisões, na ordem.
func (q *request) dispatchAll(ctx context.Context, items []item, d dispatch.Dispatcher) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = q.s.handle(ctx, it, d)
		// shortcut: se esta linha falhar depois do efeito, o evento fica só com received e a reentrega aparece como duplicate; aceitável enquanto o log for local, subir para outbox se a auditoria virar serviço remoto
		q.record(it.entry(out[i]))
	}
	return out
}

// batchCode é o código HTTP do lote a partir das decisões.
func batchCode(decisions []string) int {
	failed := slices.Contains(decisions, "error:dispatch")
	throttled := slices.Contains(decisions, "throttled")
	accepted := slices.Contains(decisions, "accepted")
	switch {
	case failed:
		return http.StatusBadGateway
	case throttled:
		return http.StatusTooManyRequests
	case accepted:
		return http.StatusAccepted
	default:
		return http.StatusOK
	}
}

// handle devolve a decisão de um alerta; uma falha não interrompe os demais do lote.
func (s *server) handle(ctx context.Context, it item, d dispatch.Dispatcher) string {
	// semáforo antes do teto: alerta barrado por vazão não gasta unidade do dia
	if !s.Sem.TryAcquire() {
		return "throttled"
	}
	defer s.Sem.Release()
	if !s.Cap.Allow() {
		return "dropped:daily_cap"
	}
	ctx, cancel := context.WithTimeout(ctx, s.CallTimeout)
	defer cancel()
	// shortcut: sem disjuntor, cada alerta tenta o Argo mesmo com ele fora; subir para um disjuntor se a rajada contra o cluster mostrar fila de timeouts
	err := d.Submit(ctx, it.name, map[string]string{
		"event-id": it.a.ID, "dataref": it.ref, "traceparent": it.tp,
		"event-ref": payload.DataRef(s.Bucket, payload.EventKey(it.a.ID)),
	})
	switch {
	case err == nil:
		return "accepted"
	case errors.Is(err, dispatch.ErrAlreadyExists):
		// shortcut: dedup só pelo nome; se o TTL do Argo apagar o Workflow, o mesmo id despacha de novo, subir para estado próprio se isso aparecer no lab
		return "duplicate"
	default:
		s.Logger.Error("despacho falhou", "event_id", it.a.ID, "code", errCode(err))
		return "error:dispatch"
	}
}

// errCode devolve só a classe do erro para o log: o código gRPC, ou o tipo Go
// quando não é gRPC. A mensagem fica de fora porque pode citar texto do alerta.
func errCode(err error) string {
	if _, ok := status.FromError(err); ok {
		return status.Code(err).String()
	}
	if c := status.FromContextError(err).Code(); c != codes.Unknown {
		return c.String()
	}
	return fmt.Sprintf("%T", err)
}

func eventIDs(items []item) []string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.a.ID
	}
	return ids
}

func (it item) entry(decision string) audit.Entry {
	return audit.Entry{TraceID: it.tp[3:35], EventID: it.a.ID, Decision: decision, Workflow: it.name}
}

// envelopeOf relê traceparent e dataref do evento já validado pelo contrato, que garante o formato.
func envelopeOf(doc []byte) (traceparent, dataref string) {
	var e struct {
		Traceparent string `json:"traceparent"`
		DataRef     string `json:"dataref"`
	}
	_ = json.Unmarshal(doc, &e)
	return e.Traceparent, e.DataRef
}
