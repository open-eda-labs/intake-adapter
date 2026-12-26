package normalize

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/open-eda-labs/intake-adapter/internal/contract"
)

// Branches do próprio agente: falha nelas não dispara o CI fixer (sem laço, ci-fixer.md).
var agentBranches = []string{"ci-fix/", "vuln-fix/"}

var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ghRun tem só os campos usados da resposta de GET /repos/{repo}/actions/runs: título, commit e autor ficam de fora.
type ghRun struct {
	ID           int64  `json:"id"`
	RunAttempt   int    `json:"run_attempt"`
	Path         string `json:"path"`
	Conclusion   string `json:"conclusion"`
	HeadSHA      string `json:"head_sha"`
	HeadBranch   string `json:"head_branch"`
	RunStartedAt string `json:"run_started_at"`
	Repository   struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	HeadRepository *struct {
		FullName string `json:"full_name"`
	} `json:"head_repository"`
}

type ciData struct {
	Repository string `json:"repository"`
	RunID      int64  `json:"run_id"`
	RunAttempt int    `json:"run_attempt"`
	Workflow   string `json:"workflow"`
	HeadSHA    string `json:"head_sha"`
	HeadBranch string `json:"head_branch"`
	StartedAt  string `json:"started_at"`
}

type ciEvent struct {
	Specversion     string `json:"specversion"`
	ID              string `json:"id"`
	Source          string `json:"source"`
	Type            string `json:"type"`
	Time            string `json:"time"`
	DataContentType string `json:"datacontenttype"`
	Subject         string `json:"subject,omitempty"`
	Traceparent     string `json:"traceparent"`
	DataRef         string `json:"dataref"`
	Data            ciData `json:"data"`
}

// FromGitHubRuns converte a lista de execuções da API do GitHub em eventos `ci.failed` (ADR-0023).
// Execução que não falhou, de fork ou de branch do agente fica fora, sem erro. Execução que o contrato
// recusa também fica fora, contada em invalid, para não travar o resto da lista. Só o corpo ilegível é erro.
func FromGitHubRuns(body []byte, o Options) (out []Alert, invalid int, err error) {
	var list struct {
		Runs *[]ghRun `json:"workflow_runs"`
	}
	if !utf8.Valid(body) {
		return nil, 0, fmt.Errorf("%w: corpo não é UTF-8", ErrInvalid)
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if list.Runs == nil {
		return nil, 0, fmt.Errorf("%w: sem workflow_runs", ErrInvalid)
	}
	for _, r := range *list.Runs {
		if !r.wanted() {
			continue
		}
		a, err := r.event(o)
		if err != nil {
			invalid++
			continue
		}
		out = append(out, a)
	}
	return out, invalid, nil
}

// wanted aplica as travas do ci-fixer.md que dependem só da execução.
func (r ghRun) wanted() bool {
	if r.Conclusion != "failure" || r.HeadRepository == nil || r.HeadRepository.FullName != r.Repository.FullName {
		return false
	}
	for _, p := range agentBranches {
		if strings.HasPrefix(r.HeadBranch, p) {
			return false
		}
	}
	return true
}

func (r ghRun) event(o Options) (Alert, error) {
	start, err := time.Parse(time.RFC3339Nano, r.RunStartedAt)
	if err != nil {
		return Alert{}, fmt.Errorf("%w: run_started_at ilegível", ErrInvalid)
	}
	repo := r.Repository.FullName
	owner, name, _ := strings.Cut(repo, "/")
	source := "/github/" + strings.ToLower(owner)
	run := strconv.FormatInt(r.ID, 10)
	id := repo + ":" + run + ":" + strconv.Itoa(r.RunAttempt)
	subject := ""
	if slug.MatchString(name) {
		subject = name
	}
	doc, err := json.Marshal(ciEvent{
		Specversion: "1.0", ID: id, Source: source, Type: "io.github.open-eda-labs.ci.failed",
		Time: o.Now().UTC().Format(time.RFC3339Nano), DataContentType: "application/json", Subject: subject,
		Traceparent: o.Traceparent(), DataRef: "https://api.github.com/repos/" + repo + "/actions/runs/" + run,
		Data: ciData{
			Repository: repo, RunID: r.ID, RunAttempt: r.RunAttempt, Workflow: r.Path,
			HeadSHA: r.HeadSHA, HeadBranch: r.HeadBranch, StartedAt: start.UTC().Format(time.RFC3339Nano),
		},
	})
	if err != nil {
		return Alert{}, err
	}
	// a causa do Validate pode citar valores do emissor; fica fora da mensagem
	if contract.Validate(doc) != nil {
		return Alert{}, fmt.Errorf("%w: execução reprovada pelo contrato", ErrInvalid)
	}
	return Alert{ID: id, Source: source, Doc: doc}, nil
}
