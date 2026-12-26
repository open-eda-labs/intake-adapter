package normalize

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/open-eda-labs/intake-adapter/internal/contract"
)

func ghOpts() Options {
	o := opts()
	o.Instance, o.DataRef = "", "" // o GitHub tira a instância do dono do repositório e o dataref da execução
	return o
}

func TestFromGitHubRunsKeepsOnlyOwnFailedRunsOutsideAgentBranches(t *testing.T) {
	as, invalid, err := FromGitHubRuns(fixture(t, "github-runs.json"), ghOpts())
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(as))
	for i, a := range as {
		ids[i] = a.ID
	}
	want := []string{"open-eda-labs/pay-command-ms:12345678901:1", "open-eda-labs/pay-command-ms:12345678902:2"}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("ids = %v, quer %v", ids, want)
	}
	// feature/ação: o contrato recusa a branch; o resto do lote segue
	if invalid != 1 {
		t.Fatalf("invalid = %d, quer 1", invalid)
	}
}

func TestFromGitHubRunsEvent(t *testing.T) {
	as, _, _ := FromGitHubRuns(fixture(t, "github-runs.json"), ghOpts())
	a := as[1]
	if a.Source != "/github/open-eda-labs" {
		t.Fatalf("source = %s", a.Source)
	}
	if err := contract.Validate(a.Doc); err != nil {
		t.Fatal(err)
	}
	var e map[string]any
	if err := json.Unmarshal(a.Doc, &e); err != nil {
		t.Fatal(err)
	}
	wantTop := map[string]any{
		"id": "open-eda-labs/pay-command-ms:12345678902:2", "source": "/github/open-eda-labs",
		"type": "io.github.open-eda-labs.ci.failed", "time": "2026-11-14T14:20:05Z", "subject": "pay-command-ms",
		"traceparent": tp, "dataref": "https://api.github.com/repos/open-eda-labs/pay-command-ms/actions/runs/12345678902",
	}
	for k, v := range wantTop {
		if e[k] != v {
			t.Errorf("%s = %v, quer %v", k, e[k], v)
		}
	}
	d := e["data"].(map[string]any)
	wantData := map[string]any{
		"repository": "open-eda-labs/pay-command-ms", "run_id": float64(12345678902), "run_attempt": float64(2),
		"workflow": ".github/workflows/ci.yml", "head_sha": "6e57a21c0ffee0ddba11c0ffee0ddba11c0ffee0",
		"head_branch": "feature/saga", "started_at": "2026-12-26T16:10:00.5Z",
	}
	if len(d) != len(wantData) {
		t.Errorf("data com %d campos, quer %d: %v", len(d), len(wantData), d)
	}
	for k, v := range wantData {
		if d[k] != v {
			t.Errorf("data.%s = %v, quer %v", k, d[k], v)
		}
	}
}

func TestFromGitHubRunsLeavesTextOfTheEmitterOut(t *testing.T) {
	as, _, _ := FromGitHubRuns(fixture(t, "github-runs.json"), ghOpts())
	for _, a := range as {
		for _, s := range []string{"Ignore", "<b>", "Pessoa", "example.test", "corrige"} {
			if strings.Contains(string(a.Doc), s) {
				t.Fatalf("%s vazou para o evento: %s", s, a.Doc)
			}
		}
	}
}

func TestFromGitHubRunsSubjectOnlyWhenSlug(t *testing.T) {
	body := strings.ReplaceAll(string(fixture(t, "github-runs.json")), "open-eda-labs/pay-command-ms", "Open-EDA-Labs/Pay.Command")
	as, invalid, err := FromGitHubRuns([]byte(body), ghOpts())
	if err != nil || invalid != 1 || len(as) != 2 {
		t.Fatalf("as=%d invalid=%d err=%v", len(as), invalid, err)
	}
	var e map[string]any
	_ = json.Unmarshal(as[0].Doc, &e)
	if _, ok := e["subject"]; ok || e["source"] != "/github/open-eda-labs" {
		t.Fatalf("subject=%v source=%v", e["subject"], e["source"])
	}
}

func TestFromGitHubRunsRejectsBody(t *testing.T) {
	for name, body := range map[string]string{
		"json":     `{"workflow_runs": [`,
		"utf8":     "{\"workflow_runs\": [], \"x\": \"\xff\"}",
		"sem runs": `{"total_count": 0}`,
	} {
		as, invalid, err := FromGitHubRuns([]byte(body), ghOpts())
		if !errors.Is(err, ErrInvalid) || as != nil || invalid != 0 {
			t.Errorf("%s: as=%v invalid=%d err=%v, quer só ErrInvalid", name, as, invalid, err)
		}
	}
}

func TestFromGitHubRunsEmptyListIsNotAnError(t *testing.T) {
	as, invalid, err := FromGitHubRuns([]byte(`{"total_count": 0, "workflow_runs": []}`), ghOpts())
	if err != nil || invalid != 0 || len(as) != 0 {
		t.Fatalf("as=%v invalid=%d err=%v", as, invalid, err)
	}
}

func TestFromGitHubRunsBadStartIsInvalid(t *testing.T) {
	body := strings.Replace(string(fixture(t, "github-runs.json")), `"2026-12-26T15:58:40Z"`, `"ontem"`, 1)
	as, invalid, _ := FromGitHubRuns([]byte(body), ghOpts())
	if invalid != 2 || len(as) != 1 {
		t.Fatalf("as=%d invalid=%d", len(as), invalid)
	}
}
