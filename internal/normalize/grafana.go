// Pacote normalize converte o webhook do Grafana em alert-events do contrato.
package normalize

import (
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

type webhook struct {
	Alerts []struct {
		Status      string            `json:"status"`
		Labels      map[string]string `json:"labels"`
		StartsAt    string            `json:"startsAt"`
		EndsAt      string            `json:"endsAt"`
		Fingerprint string            `json:"fingerprint"`
		Values      json.RawMessage   `json:"values"`
	} `json:"alerts"`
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
	if !utf8.Valid(body) {
		return nil, fmt.Errorf("%w: corpo não é UTF-8", ErrInvalid)
	}
	var w webhook
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if len(w.Alerts) == 0 {
		return nil, fmt.Errorf("%w: sem alertas", ErrInvalid)
	}
	source := "/grafana/" + o.Instance
	out := make([]Alert, 0, len(w.Alerts))
	for i, a := range w.Alerts {
		if !fingerprint.MatchString(a.Fingerprint) {
			return nil, fmt.Errorf("%w: alerta %d com fingerprint que não é hex", ErrInvalid, i)
		}
		typ := "io.github.open-eda-labs.alert." + a.Status
		if a.Status != "firing" && a.Status != "resolved" {
			return nil, fmt.Errorf("%w: alerta %d com status desconhecido", ErrInvalid, i)
		}
		start, err := time.Parse(time.RFC3339Nano, a.StartsAt)
		if err != nil {
			return nil, fmt.Errorf("%w: alerta %d com startsAt ilegível", ErrInvalid, i)
		}
		start = start.UTC()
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
		}
		// firing traz endsAt 0001-01-01; só resolved tem fim de verdade
		// endsAt ilegível dá o tempo zero (ano 1), então o teste de ano cobre o erro de Parse também
		if end, _ := time.Parse(time.RFC3339Nano, a.EndsAt); a.Status == "resolved" && end.Year() > 1 {
			d.EndsAt = end.UTC().Format(time.RFC3339Nano)
		}
		// hex (0x1p-2) a ParseFloat aceita, mas label de alerta não é lugar para isso
		if t, err := strconv.ParseFloat(l["threshold"], 64); err == nil && !strings.ContainsAny(l["threshold"], "xX") && !math.IsNaN(t) && !math.IsInf(t, 0) {
			d.Threshold = &t
		}
		d.ObservedValue = observed(a.Values)
		id := a.Fingerprint + ":" + start.Format("20060102T150405Z") + ":" + a.Status
		doc, err := json.Marshal(event{
			Specversion: "1.0", ID: id, Source: source, Type: typ,
			Time: o.Now().UTC().Format(time.RFC3339Nano), DataContentType: "application/json",
			Subject: d.Service, Traceparent: o.Traceparent(), DataRef: o.DataRef, Data: d,
		})
		if err != nil {
			return nil, fmt.Errorf("%w: alerta %d: %v", ErrInvalid, i, err)
		}
		// a causa do Validate pode citar valores do emissor; fica fora da mensagem
		if contract.Validate(doc) != nil {
			return nil, fmt.Errorf("%w: alerta %d reprovado pelo contrato", ErrInvalid, i)
		}
		out = append(out, Alert{ID: id, Source: source, Doc: doc})
	}
	return out, nil
}
