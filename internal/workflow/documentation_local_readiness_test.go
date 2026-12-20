package workflow

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/integrations"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDevelopmentLocalReadinessRefreshesValidationOnDocumentationDrift(t *testing.T) {
	t.Parallel()
	x := smallFixFixture(t, "local")
	seedAcceptanceBug(t, x)
	draft := enableDraftFixture(x)
	requirement := config.IntegrationRequirement{Provider: "documentation", Connection: "docs", Operation: "reference", Scope: "o/r#9"}
	const independent = "Review the current code independently."
	x.f.iterationOptions = developmentIterationOptions([]any{
		value.Map{"skill": config.ValidationSkill},
		[]any{
			value.Map{"instructions": "Review the versioned API reference.", "role": "reviewer", "integrations": []config.IntegrationRequirement{requirement}},
			value.Map{"instructions": independent, "role": "reviewer"},
		},
	}, []any{})

	var revision, outage atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/v2/reference" {
			t.Errorf("out-of-scope documentation request %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
			return
		}
		if outage.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		if revision.Load() {
			_, _ = io.WriteString(w, "Updated local validation guidance.")
			return
		}
		_, _ = io.WriteString(w, "Initial local validation guidance.")
	}))
	t.Cleanup(server.Close)
	registry := filepath.Join(x.f.loc.Home, "local-readiness-registry.json")
	connection := value.Map{
		"provider": "documentation", "url": server.URL + "/v2/reference",
		"documentation": value.Map{"repository": "github.com/o/r", "product": "fixture", "version": "v2"},
		"reads":         []any{value.Map{"operation": "reference", "scope": requirement.Scope, "roles": []any{"reviewer"}}},
	}
	if err := storage.Write(registry, value.Map{"version": 1, "connections": value.Map{"docs": connection}}); err != nil {
		t.Fatal(err)
	}
	before := x.f.beforeDevelop
	x.f.beforeDevelop = func(r *Runtime) {
		before(r)
		r.Engine.Dependencies = func(request Request, prior []Outcome) ([]Outcome, error) {
			if request.Invocation.Instructions == independent {
				return nil, nil
			}
			return prior, nil
		}
		r.Engine.Integrations = &integrations.Broker{
			Repository: r.Repository, PR: r.PR, Checkout: r.Directory, Locations: r.Locations, Client: server.Client(),
			Lookup: func(key string) string {
				if key == "DK_WORKFLOWS_INTEGRATIONS_FILE" {
					return registry
				}
				return ""
			},
		}
	}

	status, err := x.f.run(nil)
	if err != nil || status["state"] != "succeeded" || x.f.lastDevelop.Report["ready"] != true || draft.ready != 1 {
		t.Fatalf("initial managed local readiness failed: state=%v, ready=%v, result=%v, error=%v", status["state"], x.f.lastDevelop.Report["ready"], status["error"], err)
	}
	ctx := context.Background()
	ref := "refs/heads/dk-workflows/" + x.f.id
	head, err := gitstate.Resolve(ctx, x.remote, ref, "commit")
	if err != nil {
		t.Fatal(err)
	}
	root := x.f.id + "/pr-iteration/own_pr/"
	operation := value.String(x.f.inputs["operation"])
	validationIDs := []string{root + "0", root + "cycle-validation/" + value.Hash([]byte(operation))}
	validationState := func() ([]value.Map, []value.Map) {
		t.Helper()
		var rows, executions []value.Map
		control := x.f.last.Engine.Lifecycle
		if err := control.InspectPolicies(ctx, func(m value.Map) error {
			for _, id := range validationIDs {
				rows = append(rows, value.Obj(value.Clone(value.Obj(m["tasks"])[id])))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, id := range validationIDs {
			execution, err := x.f.last.Effects.ProjectExecutionStatus(ctx, id, operation)
			if err != nil || execution["state"] != "terminal" || value.Obj(execution["receipt"])["selected_test_result"] != "pass" {
				t.Fatalf("selected local process receipt for %s: %v, %v", id, execution, err)
			}
			executions = append(executions, execution)
		}
		return rows, executions
	}
	originalRows, originalExecutions := validationState()
	calls := value.Clone(x.f.calls)

	outage.Store(true)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || status["state"] != "blocked" || !strings.Contains(value.String(status["error"]), "temporarily-unavailable") ||
		draft.ready != 1 || draft.draft != 0 || x.created["draft"] != false || !value.Equal(calls, x.f.calls) {
		t.Fatalf("documentation outage must suspend readiness and leave the PR ready: %v, %v, %+v", status["error"], err, draft)
	}
	rows, executions := validationState()
	if !value.Equal(rows, originalRows) || !value.Equal(executions, originalExecutions) {
		t.Fatal("read outage changed the original validation checkpoints or receipts")
	}

	outage.Store(false)
	revision.Store(true)
	draft.lostDraft = true
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || status["state"] != "blocked" || draft.ready != 1 || draft.draft != 1 || x.created["draft"] != true || !value.Equal(calls, x.f.calls) {
		t.Fatalf("confirmed drift must journal one re-draft before permitting fresh work: %v, %v, %+v", status["error"], err, draft)
	}
	draft.lostDraft, draft.lostReady = false, true
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || status["state"] != "blocked" || draft.ready != 2 || draft.draft != 1 || x.created["draft"] != false || iterationReport(status)["iteration_complete"] != true {
		t.Fatalf("fresh local validation did not permit the corrected ready send: %v, %v, %+v", status["error"], err, draft)
	}
	rows, executions = validationState()
	for i, row := range rows {
		previous := originalRows[i]
		oldConsumed, newConsumed := value.Obj(previous["consumed"]), value.Obj(row["consumed"])
		var archived bool
		for _, entry := range value.List(row["attempts"]) {
			archived = archived || readinessCheckpointDigest(value.Obj(entry)) == readinessCheckpointDigest(previous)
		}
		executed, initial := executions[i], originalExecutions[i]
		if oldConsumed["fingerprint"] != newConsumed["fingerprint"] || !value.Text(newConsumed["readiness_correction"]) ||
			!archived || !value.Equal(row["retries"], previous["retries"]) ||
			value.Int(executed["attempts"]) != value.Int(initial["attempts"])+1 || value.Equal(executed["execution_receipt"], initial["execution_receipt"]) {
			t.Fatalf("local validation %s did not archive the prior receipt and run once at the original fingerprint and budget", validationIDs[i])
		}
	}
	expectedCalls := value.Obj(calls)
	expectedCalls[root+"1"] = value.Int(expectedCalls[root+"1"]) + 1
	if !value.Equal(expectedCalls, x.f.calls) {
		t.Fatalf("correction changed unaffected native work: want %v, got %v", expectedCalls, x.f.calls)
	}

	draft.lostReady = false
	status, err = x.f.run(&tasks.Continuation{})
	currentHead, headErr := gitstate.Resolve(ctx, x.remote, ref, "commit")
	receipt := value.Obj(value.Obj(iterationReport(status)["readiness"])["receipt"])
	if err != nil || headErr != nil || status["state"] != "succeeded" || x.f.lastDevelop.Report["ready"] != true ||
		draft.ready != 2 || draft.draft != 1 || currentHead != head || receipt["head"] != head || !value.Equal(expectedCalls, x.f.calls) {
		t.Fatalf("restart did not reconcile the original corrective ready receipt: %v, %v, %v, %+v", status["error"], err, headErr, draft)
	}
	finalRows, finalExecutions := validationState()
	if !value.Equal(rows, finalRows) || !value.Equal(executions, finalExecutions) {
		t.Fatal("ready response recovery replayed the fresh local validation")
	}
}
