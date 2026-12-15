package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func checkAssessmentCapabilities(native agents.Request) error {
	for _, tool := range native.Agent.Tools {
		if tool.Name == "write_file" || tool.Name == "assess_write" {
			return fmt.Errorf("independent assessor gained edit/self-assessment tool: %s", tool.Name)
		}
	}
	return nil
}

// Backend callbacks return normal diagnostics; assertions and teardown stay on
// the test goroutine. Every caller has a local bound independent of CI timeout.
func assessmentWorker(r *Runtime, inspect func(Request, value.Map) error, fenced bool) *SDKWorker {
	worker := &SDKWorker{Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, Model: "gpt-fixture"}
	worker.OnResult = worker.RecordResult
	worker.ToolsContext = func(ctx context.Context, request Request) ([]agents.Tool, error) {
		if request.Role != "reviewer" {
			return nil, errors.New("assessment inherited editing role")
		}
		return r.RepositoryToolsContext(ctx, false, request)
	}
	worker.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
		if err := checkAssessmentCapabilities(native); err != nil {
			return agents.Response{}, err
		}
		payload, err := value.Object([]byte(native.Prompt))
		if err != nil {
			return agents.Response{}, err
		}
		inputs := value.Obj(payload["inputs"])
		if inspect != nil {
			if err = inspect(Request{ID: value.String(payload["assignment"])}, inputs); err != nil {
				return agents.Response{}, err
			}
		}
		raw, _ := json.Marshal(value.Map{"complete": true, "findings": []any{}, "evidence": []any{"independent source"}, "summary": "semantic review", "policy": inputs["policy_id"], "scope": inputs["scope"], "applicability": "not_applicable", "reason": "Reviewed exact effect and current commitments independently"})
		text := completionFixtureJSON(string(raw))
		if fenced {
			text = "```json\n" + text + "\n```"
		}
		return agents.Response{Text: text}, nil
	})
	r.Engine.Worker = worker
	return worker
}

func TestActionGateAssessmentProjectedDeliveryAndJSONFence(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprint(empty), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r, request := actionFixture(t, true)
			inputs := []string{"requirements"}
			if empty {
				inputs = []string{}
			}
			paths := []string{"protected.go"}
			request.Binding = &StageBinding{Paths: &paths, Inputs: &inputs}
			request.Inputs = value.Map{"requirements": "selected original requirement", "secret": "unselected original input"}
			calls := 0
			worker := assessmentWorker(r, func(_ Request, delivered value.Map) error {
				calls++
				for _, key := range []string{"policy", "policy_id", "scope", "action", "consumed_evidence", "proposed_changes", "selected_inputs"} {
					if delivered[key] == nil {
						return fmt.Errorf("missing synthesized %s", key)
					}
				}
				if delivered["policy_id"] != "user-gate" || value.Obj(delivered["proposed_changes"])["protected.go"] != "new" || !value.Text(delivered["scope"]) {
					return fmt.Errorf("lost actual assignment: %v", delivered)
				}
				if !strings.Contains(fmt.Sprint(delivered["policy"]), "Ask me before editing sensitive behavior") {
					return errors.New("governing source not delivered")
				}
				selected := value.Obj(delivered["selected_inputs"])
				if selected["secret"] != nil || (!empty && selected["requirements"] != "selected original requirement") || (empty && selected["requirements"] != nil) {
					return fmt.Errorf("broadened original input selection: %v", selected)
				}
				return nil
			}, true)
			originalTools := worker.ToolsContext
			worker.ToolsContext = func(ctx context.Context, child Request) ([]agents.Tool, error) {
				if child.Binding == nil || !value.Equal(child.Binding.Paths, request.Binding.Paths) {
					return nil, errors.New("assessment broadened original source selection")
				}
				tools, err := originalTools(ctx, child)
				if err != nil {
					return nil, err
				}
				for _, tool := range tools {
					if tool.Name == "read_file" {
						if _, denied := tool.Execute(ctx, json.RawMessage(`{"path":"unselected.go"}`)); denied == nil {
							return nil, errors.New("assessment gained unselected source access")
						}
						if _, allowed := tool.Execute(ctx, json.RawMessage(`{"path":"protected.go"}`)); allowed != nil {
							return nil, allowed
						}
					}
				}
				return tools, nil
			}
			assessment, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false)
			if err != nil || assessment == nil || calls != 1 {
				t.Fatal(assessment, err, calls)
			}
			original, err := tasks.ValidateNativeReceipt(ctx, r.Locations, assessment.Assignment, assessment.Reference)
			if err != nil || !strings.HasPrefix(value.String(original["text"]), "```json\n") {
				t.Fatal("immutable fenced original lost", original, err)
			}
			if _, err = r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false); err != nil || calls != 1 {
				t.Fatal("fenced proof failed immutable reuse", err, calls)
			}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = validationTool(t, tools, "write_file").Execute(ctx, actionWrite(t, "protected.go", "new")); err != nil {
				t.Fatal("fenced proof failed at actual action", err)
			}
			if !value.Equal(request.Binding.Inputs, &inputs) || request.Inputs["secret"] == nil {
				t.Fatal("original request mutated")
			}
		})
	}
}

func TestActionGateAssessmentCapabilityFailureIsBounded(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"write_file", "assess_write"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			r, request := actionFixture(t, true)
			worker := assessmentWorker(r, nil, false)
			originalTools := worker.ToolsContext
			worker.ToolsContext = func(ctx context.Context, request Request) ([]agents.Tool, error) {
				tools, err := originalTools(ctx, request)
				return append(tools, agents.Tool{Name: name, Description: "Deliberately exposed invalid assessment capability", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}, Execute: func(context.Context, json.RawMessage) (any, error) { return nil, errors.New("must not execute") }}), err
			}
			backendDone := make(chan struct{})
			backend := worker.Backend
			worker.Backend = leafBackend(func(ctx context.Context, n agents.Request) (agents.Response, error) {
				defer close(backendDone)
				return backend.Run(ctx, n, nil)
			})
			_, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false)
			if err == nil || !strings.Contains(err.Error(), "independent assessor gained") || ctx.Err() != nil {
				t.Fatal("bad capability did not terminate with ordinary diagnostic", err, ctx.Err())
			}
			select {
			case <-backendDone:
			default:
				t.Fatal("backend teardown not joined")
			}
			if len(worker.slots) != 0 {
				t.Fatal("SDK execution slot leaked after failure")
			}
		})
	}
}

func TestActionGateDistinctSemanticPolicyTasksPreserveReuse(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, request := actionFixture(t, true)
	second := request.DecisionPolicies.Bindings[0]
	second.Policy.ID = "second-gate"
	request.DecisionPolicies.Bindings = append(request.DecisionPolicies.Bindings, second)
	request.ID = tasks.ID()
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, request.DecisionPolicies)
	if err := r.Engine.Lifecycle.Admit(ctx, "two-semantic-policies"); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	calls := 0
	assessmentWorker(r, func(request Request, inputs value.Map) error {
		calls++
		ids[value.String(inputs["policy_id"])] = request.ID
		return nil
	}, false)
	saved := map[string]*policies.Assessment{}
	for _, policy := range []string{"user-gate", "second-gate"} {
		a, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), policy, false)
		if err != nil {
			t.Fatal(policy, err)
		}
		saved[policy] = a
	}
	if calls != 2 || ids["user-gate"] == ids["second-gate"] {
		t.Fatal("native task identity collision", ids, calls)
	}
	before, err := r.Engine.Lifecycle.ReadAdmission(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range []string{"second-gate", "user-gate"} {
		a, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), policy, false)
		if err != nil || !value.Equal(a, saved[policy]) {
			t.Fatal("wrong immutable reuse", policy, a, err)
		}
	}
	after, err := r.Engine.Lifecycle.ReadAdmission(ctx)
	if err != nil || calls != 2 || !value.Equal(before, after) {
		t.Fatal("reuse changed retained history/allowance", err, calls)
	}
	// A refreshed consumed input keeps the task identity. Existing engine refresh
	// admission must reject silent replacement; the sibling original stays intact.
	request.Inputs["worker_safe"] = false
	_, err = r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false)
	if err == nil || calls != 2 {
		t.Fatal("fresh evidence silently forked a new budget", err, calls)
	}
	request.Inputs["worker_safe"] = true
	a, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "second-gate", false)
	if err != nil || !value.Equal(a, saved["second-gate"]) || calls != 2 {
		t.Fatal("refresh attempt damaged sibling receipt", a, err, calls)
	}
}

func TestActionGateSourceCallbackRequiredParentsAndExpandedEffects(t *testing.T) {
	t.Parallel()
	for _, effect := range []string{"exact", "extra-directory", "extra-file", "parent-mode", "existing-parent-mode", "symlink-parent"} {
		t.Run(effect, func(t *testing.T) {
			t.Parallel()
			b, request, _ := validationFixture(t, "local")
			parent := filepath.Join(b.Directory, "new")
			if effect == "existing-parent-mode" {
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if effect == "symlink-parent" {
				if err := os.Mkdir(filepath.Join(b.Directory, "foreign"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("foreign", parent); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			op := ValidationOperation{ID: "nested-source", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{{Path: "new/nested/source.go", Kind: "add", After: value.Hash([]byte("new")), AfterMode: 0600}}, Execute: func(context.Context) (value.Map, error) {
				calls++
				if err := os.MkdirAll(filepath.Join(parent, "nested"), 0755); err != nil {
					return nil, err
				}
				if err := os.WriteFile(filepath.Join(parent, "nested/source.go"), []byte("new"), 0600); err != nil {
					return nil, err
				}
				switch effect {
				case "extra-directory":
					return nil, os.Mkdir(filepath.Join(b.Directory, "extra"), 0755)
				case "extra-file":
					return nil, os.WriteFile(filepath.Join(parent, "extra"), []byte("foreign"), 0600)
				case "parent-mode", "existing-parent-mode":
					return nil, os.Chmod(parent, 0777)
				}
				return value.Map{"exact": true}, nil
			}}
			b.Operations = []ValidationOperation{op}
			paths := []string{"regression_test.go", "new"}
			request.Binding = &StageBinding{Paths: &paths}
			r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config}, Validation: b}
			tools, err := r.RepositoryTools(true, request)
			if effect == "symlink-parent" {
				if err == nil || calls != 0 {
					t.Fatal("alias broadened declared scope", err, calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
			if effect == "exact" {
				if err != nil || calls != 1 || value.Obj(result)["exact"] != true {
					t.Fatal("necessary parents treated as expansion", result, err, calls)
				}
				return
			}
			if err == nil || calls != 1 || value.Obj(result)["effect_uncertain"] != true {
				t.Fatal("expanded resource/mode accepted", result, err, calls)
			}
			got, readErr := os.ReadFile(filepath.Join(parent, "nested/source.go"))
			if readErr != nil || string(got) != "new" {
				t.Fatal("observed bytes were rolled back", readErr)
			}
		})
	}
}

func TestActionGateDeclaredSourceCapabilityEndpoints(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"modify", "delete", "mode", "rename-old", "rename-new", "captured", "alias", "moved-alias", "add", "allowed-delete", "allowed-mode", "allowed-rename"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			b, request, _ := validationFixture(t, "local")
			for _, name := range []string{"allowed.go", "outside.go"} {
				if err := os.WriteFile(filepath.Join(b.Directory, name), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			paths := []string{"regression_test.go", "allowed.go", "new.go"}
			request.Binding = &StageBinding{Paths: &paths}
			change := policies.Change{Path: "outside.go", Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}
			allowed := strings.HasPrefix(kind, "allowed-") || kind == "add"
			switch kind {
			case "delete", "allowed-delete":
				change.Kind = "delete"
				change.After = ""
				change.AfterMode = 0
			case "mode", "allowed-mode":
				change.Kind = "mode"
				change.After = change.Before
				change.AfterMode = 0700
			case "rename-old":
				change.Kind = "rename"
				change.PreviousPath = "outside.go"
				change.Path = "new.go"
			case "rename-new":
				change.Kind = "rename"
				change.PreviousPath = "allowed.go"
			case "captured":
				request.Binding = nil
				request.sourceFiles = map[string]bool{"regression_test.go": true, "allowed.go": true}
			case "alias", "moved-alias":
				if err := os.Mkdir(filepath.Join(b.Directory, "inside"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(b.Directory, "outside"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(b.Directory, "outside/file.go"), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
				target := "outside"
				if kind == "moved-alias" {
					target = "inside"
					if err := os.WriteFile(filepath.Join(b.Directory, "inside/file.go"), []byte("old"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink(target, filepath.Join(b.Directory, "alias")); err != nil {
					t.Fatal(err)
				}
				paths = append(paths, "alias", "inside")
				change.Path = "alias/file.go"
			case "add":
				change = policies.Change{Path: "new.go", Kind: "add", After: value.Hash([]byte("new")), AfterMode: 0600}
			case "allowed-rename":
				change.Kind = "rename"
				change.PreviousPath = "allowed.go"
				change.Path = "new.go"
			}
			if strings.HasPrefix(kind, "allowed-") && kind != "allowed-rename" {
				change.Path = "allowed.go"
			}
			calls := 0
			op := ValidationOperation{ID: "declared-scope", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{change}, Execute: func(context.Context) (value.Map, error) {
				calls++
				path := filepath.Join(b.Directory, change.Path)
				switch change.Kind {
				case "delete":
					return nil, os.Remove(path)
				case "mode":
					return nil, os.Chmod(path, os.FileMode(change.AfterMode))
				case "rename":
					if err := os.Rename(filepath.Join(b.Directory, change.PreviousPath), path); err != nil {
						return nil, err
					}
				}
				return value.Map{"exact": true}, os.WriteFile(path, []byte("new"), os.FileMode(change.AfterMode))
			}}
			b.Operations = []ValidationOperation{op}
			r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config}, Validation: b}
			tools, err := r.RepositoryTools(true, request)
			if kind == "moved-alias" && err == nil {
				if e := os.Remove(filepath.Join(b.Directory, "alias")); e != nil {
					t.Fatal(e)
				}
				if e := os.Symlink("outside", filepath.Join(b.Directory, "alias")); e != nil {
					t.Fatal(e)
				}
			}
			if err == nil {
				_, err = runValidation(validationTool(t, tools, "run_validation"), op.ID)
			}
			if allowed {
				if err != nil || calls != 1 {
					t.Fatal("explicitly scoped effect denied", kind, err, calls)
				}
			} else if err == nil || calls != 0 {
				t.Fatal("known out-of-scope effect reached callback", kind, err, calls)
			}
		})
	}
}

func TestActionGateConsumedKnowledgeFreshBeforeDeliveredWrite(t *testing.T) {
	t.Parallel()
	for _, relevant := range []bool{false, true} {
		t.Run(fmt.Sprint(relevant), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r, request := actionFixture(t, true)
			// Canonical identity is required by the existing decision/knowledge store.
			r.Repository = "github.com/o/r"
			r.Engine.Repository = r.Repository
			request.DecisionPolicies = policyFixture(t, r.Locations, r.Repository, "protected.go", false)
			request.DecisionPolicies.Bindings[0].Policy.Scope.Semantic = "changes authentication behavior"
			request.ID = tasks.ID()
			r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, request.DecisionPolicies)
			if err := r.Engine.Lifecycle.Admit(ctx, "consumed-knowledge"); err != nil {
				t.Fatal(err)
			}
			paths := []string{"protected.go"}
			request.Binding = &StageBinding{Paths: &paths}
			store, err := r.decisionStore()
			if err != nil {
				t.Fatal(err)
			}
			knowledge := workflowKnowledge(t, store, "selected", "protected.go")
			saveWorkflowKnowledge(t, store, knowledge)
			request, err = r.RefreshDecisionContext(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			assessmentWorker(r, func(_ Request, inputs value.Map) error {
				calls++
				selected := value.Obj(value.Obj(inputs["selected_inputs"])["repository_decisions"])
				if len(value.List(value.Obj(selected["knowledge"])["entries"])) != 1 {
					return errors.New("assessment lost selected knowledge")
				}
				return nil
			}, false)
			assessment, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false)
			if err != nil {
				t.Fatal(err)
			}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			if relevant {
				knowledge.Revision++
				knowledge.Flake.Observation = "Relevant observed evidence changed"
				saveWorkflowKnowledge(t, store, knowledge)
			} else {
				saveWorkflowKnowledge(t, store, workflowKnowledge(t, store, "unrelated", "elsewhere.go"))
			}
			_, err = validationTool(t, tools, "write_file").Execute(ctx, actionWrite(t, "protected.go", "new"))
			if relevant {
				if err == nil || !strings.Contains(err.Error(), "selection changed before action") {
					t.Fatal("stale consumed evidence released delivered writer", err)
				}
				data, _ := os.ReadFile(filepath.Join(r.Directory, "protected.go"))
				if string(data) != "old" {
					t.Fatal("freshness checked after application")
				}
				// Keep historical proof and budgets intact: freshness invalidates its use,
				// it never deletes or rewrites the completed native assessment.
				if _, err = tasks.ValidateNativeReceipt(ctx, r.Locations, assessment.Assignment, assessment.Reference); err != nil {
					t.Fatal("stale proof was destructively discarded", err)
				}
			} else if err != nil || calls != 1 {
				t.Fatal("unrelated knowledge invalidated exact effect", err, calls)
			}
		})
	}
}

func TestActionGateAuthorityOnlyFailureDurablyPreventsReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b, request, _ := validationFixture(t, "local")
	b.Repository = "remote:github.com/o/r"
	profile, err := b.Config.Validation(b.Repository, "", request.Validation)
	if err != nil {
		t.Fatal(err)
	}
	request.ValidationProfile = &profile
	pref, err := preferences.New(b.Config.Locations, b.Directory, b.Repository)
	if err != nil {
		t.Fatal(err)
	}
	record := value.Map{"id": "gate", "owner": value.Map{"type": "user"}, "prompt": "Ask before changing selected code", "scope": value.Map{"include": []any{value.Map{"type": "file", "path": "regression_test.go"}}}}
	proposal, err := pref.Prepare(value.Map{"upsert": []any{record}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pref.Commit(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	originalPrefs, err := os.ReadFile(pref.Path)
	if err != nil {
		t.Fatal(err)
	}
	policy := policies.Policy{ID: "gate", Source: policies.Source{Kind: "preference", ID: "gate", Quote: "Ask before changing selected code"}, Instruction: "Ask before changing selected code", Interpretation: "structured"}
	p, err := (policies.Resolver{Locations: b.Config.Locations, Repository: b.Repository, Directory: b.Directory}).Admit("original", policies.Admission{Policies: []policies.Policy{policy}})
	if err != nil {
		t.Fatal(err)
	}
	request.ID = tasks.ID()
	request.DecisionPolicies = p
	control := repairControl(t, b.Config.Locations, request.ID, p)
	r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config, Lifecycle: control}, Validation: b}
	calls := 0
	op := ValidationOperation{ID: "authority-only", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{{Path: "regression_test.go", Kind: "modify", Before: value.Hash([]byte("selected regression test")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}, Execute: func(context.Context) (value.Map, error) {
		calls++
		if err := os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("new"), 0600); err != nil {
			return nil, err
		}
		record["prompt"] = "A changed governing instruction"
		proposal, err := pref.Prepare(value.Map{"upsert": []any{record}})
		if err != nil {
			return nil, err
		}
		_, err = pref.Commit(ctx, proposal)
		return value.Map{"observed": "exact source bytes applied"}, err
	}}
	b.Operations = []ValidationOperation{op}
	tools, err := r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	run := validationTool(t, tools, "run_validation")
	if _, err = runValidation(run, op.ID); err == nil || calls != 0 {
		t.Fatal("missing initial source permission", err, calls)
	}
	if permitActionQuestions(t, &r) != 1 {
		t.Fatal("missing exact action question")
	}
	result, err := runValidation(run, op.ID)
	if err == nil || calls != 1 || value.Obj(result)["effect_uncertain"] != true {
		t.Fatal("authority-only failure not returned as uncertainty", result, err, calls)
	}
	store, err := b.executionStore()
	if err != nil {
		t.Fatal(err)
	}
	status, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
	receipt := value.Obj(status["receipt"])
	if err != nil || status["state"] != "terminal" || receipt["effect_uncertain"] != true || receipt["authority_current"] != false || value.Obj(receipt["callback_receipt"])["observed"] != "exact source bytes applied" {
		t.Fatal("durable receipt disagrees with actual uncertainty", status, err)
	}
	// Explicit fixture restoration proves replay denial is durable; the controller
	// never rolls back the observed effect or governing source itself.
	if err = storage.Atomic(pref.Path, originalPrefs); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("selected regression test"), 0600); err != nil {
		t.Fatal(err)
	}
	tools, err = r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(validationTool(t, tools, "run_validation"), op.ID); err == nil || calls != 1 || !strings.Contains(err.Error(), "retained receipt prohibits replay") {
		t.Fatal("authority-only uncertainty replayed after restoration", err, calls)
	}
	again, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
	if err != nil || !value.Equal(status, again) {
		t.Fatal("replay denial rewrote original receipt", again, err)
	}
}

func TestActionGateDismissalClassificationExactPermission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, request := dismissalWorkflow(t)
	// Both values are supported by the same observed finding. Only the proposed
	// classification changes between the two gated dispatch attempts.
	r.Web.(*workflowFinding).state["dismissal_options"] = []any{"WONT_FIX", "FALSE_POSITIVE"}
	request.Inputs["action"] = "suggestion-dismiss"
	request.Inputs["dismissal_reason"] = "WONT_FIX"
	p := policyFixture(t, r.Locations, r.Repository, "tests/integration/_schema.py", false)
	request.ID = tasks.ID()
	request.DecisionPolicies = p
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, p)
	if err := r.Engine.Lifecycle.Admit(ctx, "classification-controller-fixture"); err != nil {
		t.Fatal(err)
	}
	// Exercise the actual suggestion handler/authorizer directly. Engine.Execute
	// additionally rejects changed immutable root inputs before handler dispatch.
	_, err := r.addressFeedback(ctx, request)
	if err == nil || r.Web.(*workflowFinding).writes != 0 {
		t.Fatal("initial dismissal ungated", err)
	}
	if permitActionQuestions(t, r) != 1 {
		t.Fatal("missing WONT_FIX permission")
	}
	if err = r.Engine.Lifecycle.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	ctx = tasks.WithContinuation(ctx, tasks.Continuation{Retry: true})
	request.Inputs["dismissal_reason"] = "FALSE_POSITIVE"
	_, err = r.addressFeedback(ctx, request)
	if err == nil || r.Web.(*workflowFinding).writes != 0 {
		t.Fatal("classification changed under old permit", err)
	}
	state, err := policies.Read(ctx, r.Engine.Lifecycle)
	if err != nil {
		t.Fatal(err)
	}
	unresolved := 0
	for _, question := range state.Questions {
		if question.Answer == nil {
			unresolved++
		}
	}
	if unresolved != 1 {
		t.Fatal("new classification lacked distinct sourced question", state)
	}
	// Restore the unchanged permitted payload; it must execute once, and journal
	// reconciliation may observe it without sending a second dismissal.
	if err = r.Engine.Lifecycle.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	request.Inputs["dismissal_reason"] = "WONT_FIX"
	out, err := r.addressFeedback(ctx, request)
	if err != nil || !out.Complete || r.Web.(*workflowFinding).writes != 1 || r.Web.(*workflowFinding).state["dismissal_reason"] != "WONT_FIX" {
		t.Fatal("unchanged permission failed exact dispatch", out, err)
	}
	operation := value.Obj(out.Report["suggestion"])["operation"]
	request.Inputs = value.Map{"action": "suggestion-reconcile", "operation": operation}
	if out, err = r.addressFeedback(ctx, request); err != nil || !out.Complete || r.Web.(*workflowFinding).writes != 1 {
		t.Fatal("journal reconciliation repeated effect", out, err)
	}
}

func TestActionGateAssessmentRejectsMalformedOrChangedNativeScope(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"prose", "malformed", "changed-scope", "changed-policy"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r, request := actionFixture(t, true)
			worker := assessmentWorker(r, nil, false)
			backend := worker.Backend
			worker.Backend = leafBackend(func(ctx context.Context, n agents.Request) (agents.Response, error) {
				response, err := backend.Run(ctx, n, nil)
				if err != nil {
					return response, err
				}
				report, err := value.StructuredReport(response.Text)
				if err != nil {
					return agents.Response{}, err
				}
				if kind == "changed-scope" {
					report["scope"] = value.Hash([]byte("unassigned scope"))
				}
				if kind == "changed-policy" {
					report["policy"] = "unassigned-policy"
				}
				raw, err := json.Marshal(report)
				if err != nil {
					return agents.Response{}, err
				}
				response.Text = "```json\n" + string(raw) + "\n```"
				if kind == "prose" {
					response.Text = "A claimed safe action\n" + response.Text
				}
				if kind == "malformed" {
					response.Text = strings.TrimSuffix(response.Text, "\n```")
				}
				return response, nil
			})
			if _, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false); err == nil {
				t.Fatal("malformed/unassigned original became independent proof", kind)
			}
			state, err := policies.Read(ctx, r.Engine.Lifecycle)
			if err != nil || len(state.Assessments) != 0 {
				t.Fatal("failed native report stored an exemption", state, err)
			}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = validationTool(t, tools, "write_file").Execute(ctx, actionWrite(t, "protected.go", "new")); err == nil {
				t.Fatal("failed proof released writer")
			}
		})
	}
}

func TestActionGateEditingNativeReceiptCannotSelfExempt(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, request := actionFixture(t, true)
	request = r.bindActionGate(request)
	evidence, err := request.actionGate.evidence(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	action, err := writeDecisionAction(filepath.Join(r.Directory, "protected.go"), writeArguments{Path: "protected.go", Content: "new", Expected: value.Hash([]byte("old"))})
	if err != nil {
		t.Fatal(err)
	}
	action.Evidence = value.MustDigest(value.Map{"effect": action.Evidence, "consumed": evidence})
	c := policyWriteContext(request, nil)
	c.Evidence = evidence
	scope, err := request.actionGate.resolver.AssessmentActionScope(ctx, r.Engine.Lifecycle, c, action, request.DecisionPolicies.Bindings[0])
	if err != nil {
		t.Fatal(err)
	}
	reason := "Worker asserts an independent safe result"
	worker := &SDKWorker{Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, Model: "gpt-fixture"}
	worker.OnResult = worker.RecordResult
	worker.Backend = leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		raw, _ := json.Marshal(value.Map{"complete": true, "findings": []any{}, "evidence": []any{}, "policy": "user-gate", "scope": scope, "applicability": "not_applicable", "reason": reason})
		return agents.Response{Text: "```json\n" + string(raw) + "\n```"}, nil
	})
	editing := Request{ID: request.ID + "/editing-worker", Role: "implementation", Invocation: config.Invocation{Instructions: "A bounded editing assignment"}, Inputs: value.Map{}}
	out, err := worker.Execute(ctx, editing)
	if err != nil {
		t.Fatal(err)
	}
	reference, err := tasks.NativeReceiptReference(ctx, r.Locations, editing.ID, out.Evidence, out.Original, out.NativeReceipt)
	if err != nil {
		t.Fatal(err)
	}
	if err = policies.RecordAssessment(ctx, r.Engine.Lifecycle, request.DecisionPolicies, r.policyResolver(), c, action, "user-gate", editing.ID, reference, "not_applicable", reason); err == nil {
		t.Fatal("editing native role self-granted applicability exemption")
	}
	state, err := policies.Read(ctx, r.Engine.Lifecycle)
	if err != nil || len(state.Assessments) != 0 {
		t.Fatal("invalid role stored proof", state, err)
	}
	original, err := tasks.ValidateNativeReceipt(ctx, r.Locations, editing.ID, reference)
	if err != nil || original["agent"] != "implementation" {
		t.Fatal("denial rewrote original editing receipt", original, err)
	}
}
