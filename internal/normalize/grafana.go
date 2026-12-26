// Pacote normalize converte o webhook do Grafana em alert-events do contrato.
package normalize

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/open-eda-labs/intake-adapter/internal/contract"
)

// NewTraceparent é um traceparent W3C novo (versão 00), o início do trace de cada evento (D-12).
func NewTraceparent() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b) // crypto/rand.Read nunca falha desde o Go 1.24
	return "00-" + hex.EncodeToString(b[:16]) + "-" + hex.EncodeToString(b[16:]) + "-01"
}

// ErrInvalid marca entrada que nunca vai virar evento; o servidor responde 400.
var ErrInvalid = errors.New("webhook inválido")

type Options struct {
	Instance    string
	DataRef     string
	Now         func() time.Time
	Traceparent func() string
}

// Alert é um evento pronto: Doc é o CloudEvent em JSON.
type Alert struct {
	ID, Source string
	Doc        []byte
}

type grafanaAlert struct {
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	StartsAt    string            `json:"startsAt"`
	EndsAt      string            `json:"endsAt"`
	Fingerprint string            `json:"fingerprint"`
	Values      json.RawMessage   `json:"values"`
}

type webhook struct {
	Alerts []grafanaAlert `json:"alerts"`
}

type data struct {
	Fingerprint   string   `json:"fingerprint"`
	Service       string   `json:"service"`
	Environment   string   `json:"environment,omitempty"`
	RuleID        string   `json:"rule_id"`
	RuleName      string   `json:"rule_name"`
	Severity      string   `json:"severity"`
	StartsAt      string   `json:"starts_at"`
	EndsAt        string   `json:"ends_at,omitempty"`
	Metric        string   `json:"metric,omitempty"`
	ObservedValue *float64 `json:"observed_value,omitempty"`
	Threshold     *float64 `json:"threshold,omitempty"`
	Unit          string   `json:"unit,omitempty"`
}

type event struct {
	Specversion     string `json:"specversion"`
	ID              string `json:"id"`
	Source          string `json:"source"`
	Type            string `json:"type"`
	Time            string `json:"time"`
	DataContentType string `json:"datacontenttype"`
	Subject         string `json:"subject,omitempty"`
	Traceparent     string `json:"traceparent"`
	DataRef         string `json:"dataref"`
	Data            data   `json:"data"`
}

// mesmo padrão de rule_name do schema; Go não aceita o lookahead final, que só trata \n.
var ruleName = regexp.MustCompile(`^[A-Za-z0-9À-ÖØ-öø-ÿ][A-Za-z0-9À-ÖØ-öø-ÿ ._()-]{0,63}$`)

// fingerprint do Grafana é hex; o schema aceita mais (identifier), então o adapter fecha aqui.
var fingerprint = regexp.MustCompile(`^[0-9a-f]{1,64}$`)

var severities = map[string]bool{"critical": true, "high": true, "medium": true, "low": true, "info": true}

// observed lê `values` (suposição sobre o Grafana) sem rejeitar o lote: só uma
// entrada numérica finita vira valor; null, texto ou fora de faixa omitem.
func observed(raw json.RawMessage) *float64 {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || len(m) != 1 {
		return nil
	}
	for _, r := range m {
		var v *float64 // aceita só número: null vira nil, texto, booleano e estruturas dão erro
		if json.Unmarshal(r, &v) != nil {
			return nil
		}
		return v
	}
	return nil
}

func FromGrafana(body []byte, o Options) ([]Alert, error) {
	w, err := parseWebhook(body)
	if err != nil {
		return nil, err
	}
	source := "/grafana/" + o.Instance
	out := make([]Alert, 0, len(w.Alerts))
	for i, a := range w.Alerts {
		al, err := toEvent(a, i, source, o)
		if err != nil {
			return nil, err
		}
		out = append(out, al)
	}
	return out, nil
}

func parseWebhook(body []byte) (webhook, error) {
	var w webhook
	if !utf8.Valid(body) {
		return w, fmt.Errorf("%w: corpo não é UTF-8", ErrInvalid)
	}
	if err := json.Unmarshal(body, &w); err != nil {
		return w, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if len(w.Alerts) == 0 {
		return w, fmt.Errorf("%w: sem alertas", ErrInvalid)
	}
	return w, nil
}

// start confere fingerprint, status e startsAt, nessa ordem, e devolve o início em UTC.
func (a grafanaAlert) start(i int) (time.Time, error) {
	if !fingerprint.MatchString(a.Fingerprint) {
		return time.Time{}, fmt.Errorf("%w: alerta %d com fingerprint que não é hex", ErrInvalid, i)
	}
	if a.Status != "firing" && a.Status != "resolved" {
		return time.Time{}, fmt.Errorf("%w: alerta %d com status desconhecido", ErrInvalid, i)
	}
	start, err := time.Parse(time.RFC3339Nano, a.StartsAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: alerta %d com startsAt ilegível", ErrInvalid, i)
	}
	return start.UTC(), nil
}

// data monta o corpo do evento; só texto que passa pelos padrões do contrato sobrevive.
func (a grafanaAlert) data(start time.Time) data {
	l := a.Labels
	ruleID := l["rule_id"]
	if ruleID == "" {
		ruleID = l["__alert_rule_uid__"]
	}
	name := l["alertname"]
	if !ruleName.MatchString(name) {
		name = ruleID
	}
	sev := l["severity"]
	if !severities[sev] {
		sev = "unknown"
	}
	d := data{
		Fingerprint: a.Fingerprint, Service: l["service"], Environment: l["environment"],
		RuleID: ruleID, RuleName: name, Severity: sev,
		StartsAt: start.Format(time.RFC3339Nano), Metric: l["metric"], Unit: l["unit"],
		Threshold: threshold(l["threshold"]), ObservedValue: observed(a.Values),
	}
	// firing traz endsAt 0001-01-01; só resolved tem fim de verdade
	if end, _ := time.Parse(time.RFC3339Nano, a.EndsAt); a.Status == "resolved" && end.Year() > 1 {
		d.EndsAt = end.UTC().Format(time.RFC3339Nano)
	}
	return d
}

// threshold lê o label como número finito; hex (0x1p-2) a ParseFloat aceita, mas label de alerta não é lugar para isso.
func threshold(label string) *float64 {
	t, err := strconv.ParseFloat(label, 64)
	if err != nil || strings.ContainsAny(label, "xX") || math.IsNaN(t) || math.IsInf(t, 0) {
		return nil
	}
	return &t
}

func toEvent(a grafanaAlert, i int, source string, o Options) (Alert, error) {
	start, err := a.start(i)
	if err != nil {
		return Alert{}, err
	}
	d := a.data(start)
	id := a.Fingerprint + ":" + start.Format("20060102T150405Z") + ":" + a.Status
	doc, err := json.Marshal(event{
		Specversion: "1.0", ID: id, Source: source, Type: "io.github.open-eda-labs.alert." + a.Status,
		Time: o.Now().UTC().Format(time.RFC3339Nano), DataContentType: "application/json",
		Subject: d.Service, Traceparent: o.Traceparent(), DataRef: o.DataRef, Data: d,
	})
	if err != nil {
		return Alert{}, fmt.Errorf("%w: alerta %d: %v", ErrInvalid, i, err)
	}
	// a causa do Validate pode citar valores do emissor; fica fora da mensagem
	if contract.Validate(doc) != nil {
		return Alert{}, fmt.Errorf("%w: alerta %d reprovado pelo contrato", ErrInvalid, i)
	}
	return Alert{ID: id, Source: source, Doc: doc}, nil
}
