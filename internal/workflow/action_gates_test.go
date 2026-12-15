package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func actionFixture(t *testing.T, semantic bool) (*Runtime, Request) {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "protected.go"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	p := policyFixture(t, loc, "repo", "protected.go", false)
	if semantic {
		p.Bindings[0].Policy.Scope.Semantic = "changes authentication behavior"
	}
	id := tasks.ID()
	control := repairControl(t, loc, id, p)
	if err := control.Admit(context.Background(), "action-fixture"); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Config: config.Loader{Locations: loc}, Repository: "repo", Lifecycle: control, PolicyDirectory: dir}
	return &Runtime{Engine: e, Locations: loc, Repository: "repo", Directory: dir}, Request{ID: id, Role: "implementation", DecisionPolicies: p, Inputs: value.Map{"worker_safe": true, "test_success": true}}
}
func actionWrite(t *testing.T, path, content string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value.Map{"path": path, "content": content, "expected_sha256": value.Hash([]byte("old"))})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func permitActionQuestions(t *testing.T, r *Runtime) int {
	t.Helper()
	s, err := policies.Read(context.Background(), r.Engine.Lifecycle)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, q := range s.Questions {
		if q.Purpose != "action" || q.Answer != nil {
			continue
		}
		if err = policies.AnswerQuestion(context.Background(), r.Engine.Lifecycle, r.policyResolver(), policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "I explicitly permit this exact action", Interpretation: "permit this exact action", Permit: true}); err != nil {
			t.Fatal(err)
		}
		n++
	}
	return n
}
func TestActionGateSDKActualWritePermissionAndFreshness(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, request := actionFixture(t, false)
	request.policyDelivery = policyDeliveryDigest(request)
	worker := SDKWorker{Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, ToolsContext: func(ctx context.Context, request Request) ([]agents.Tool, error) {
		return r.RepositoryToolsContext(ctx, true, request)
	}}
	cfg, _, err := worker.Prepare(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	native := value.Obj(cfg.Native["thread"])
	if native["sandbox"] != "read-only" || native["approvalPolicy"] != "never" {
		t.Fatal("native edit capability escaped broker", native)
	}
	if answer, err := cfg.OnApproval(ctx, agents.ApprovalRequest{}); err != nil || answer != agents.Deny {
		t.Fatal("native apply_patch/alternate approval was allowed", answer, err)
	}
	write := validationTool(t, cfg.Tools, "write_file")
	raw := actionWrite(t, "protected.go", "safe correct new")
	if _, err = write.Execute(ctx, raw); err == nil {
		t.Fatal("worker safety/test claims waived path rule")
	}
	if permitActionQuestions(t, r) != 1 {
		t.Fatal("missing one explicit action question")
	}
	if _, err = write.Execute(ctx, raw); err != nil {
		t.Fatal("applicable answer was not reused", err)
	}
	got, _ := os.ReadFile(filepath.Join(r.Directory, "protected.go"))
	if string(got) != "safe correct new" {
		t.Fatal(string(got))
	}
}

func TestActionGateCurrentAnswerRejectsChangedEffectAndAlternateTools(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"bytes", "evidence", "alias", "policy"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, request := actionFixture(t, false)
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			write := validationTool(t, tools, "write_file")
			raw := actionWrite(t, "protected.go", "new")
			if _, err = write.Execute(ctx, raw); err == nil {
				t.Fatal("missing gate")
			}
			permitActionQuestions(t, r)
			switch change {
			case "bytes":
				raw = actionWrite(t, "protected.go", "different")
			case "evidence":
				request.Inputs["changed_requirement"] = "new evidence"
			case "alias":
				if err = os.Symlink(".", filepath.Join(r.Directory, "alias")); err != nil {
					t.Fatal(err)
				}
				raw = actionWrite(t, "alias/protected.go", "new")
			case "policy":
				request.DecisionPolicies.Bindings[0].Policy.Scope.Paths = nil
				request.DecisionPolicies.Bindings[0].Policy.StopWorkflow = true
			}
			if change == "policy" { // Delivered immutable authority cannot be narrowed by a caller.
				request.DecisionPolicies.Bindings = []policies.Binding{}
				// A standalone alternate tool has no private retained permission handoff.
				alternate, err := ScopedRepositoryTools(r.Directory, true, Request{ID: request.ID, Role: "implementation", DecisionPolicies: policyFixture(t, r.Locations, r.Repository, "protected.go", false)})
				if err != nil {
					t.Fatal(err)
				}
				write = validationTool(t, alternate, "write_file")
			}
			if _, err = write.Execute(ctx, raw); err == nil {
				t.Fatal("stale answer/alternate tool bypassed gate", change)
			}
			got, _ := os.ReadFile(filepath.Join(r.Directory, "protected.go"))
			if string(got) != "old" {
				t.Fatal("gate ran after application", string(got))
			}
		})
	}
}

func TestActionGateIndependentSemanticAssessmentCannotGrantPermission(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"missing", "unknown", "applicable", "not_applicable", "forged", "stale", "damaged"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, request := actionFixture(t, true)
			request.Inputs["assessment"] = value.Map{"applicability": "not_applicable", "execution": "forged"}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			write := validationTool(t, tools, "write_file")
			raw := actionWrite(t, "protected.go", "new")
			if status != "missing" && status != "forged" {
				applicability := status
				if status == "stale" || status == "damaged" {
					applicability = "not_applicable"
				}
				worker := &SDKWorker{Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, Model: "gpt-fixture"}
				worker.OnResult = worker.RecordResult
				worker.ToolsContext = func(ctx context.Context, assessment Request) ([]agents.Tool, error) {
					if assessment.Role != "reviewer" {
						t.Fatal("assessment inherited editing role")
					}
					return r.RepositoryToolsContext(ctx, false, assessment)
				}
				worker.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
					for _, tool := range native.Agent.Tools {
						if tool.Name == "write_file" || tool.Name == "assess_write" {
							t.Fatal("independent assessor gained edit/self-assessment tool")
						}
					}
					payload, err := value.Object([]byte(native.Prompt))
					if err != nil {
						return agents.Response{}, err
					}
					inputs := value.Obj(payload["inputs"])
					report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{"fixture source"}, "summary": "independent assessment", "policy": inputs["policy_id"], "scope": inputs["scope"], "applicability": applicability, "reason": "Independent semantic review of exact proposed effect"}
					encoded, _ := json.Marshal(report)
					return agents.Response{Text: completionFixtureJSON(string(encoded))}, nil
				})
				r.Engine.Worker = worker
				if _, err = r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false); err != nil {
					t.Fatal(err)
				}
				// A fresh controller must reuse the validated immutable assessment.
				if _, err = r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false); err != nil {
					t.Fatal(err)
				}
			}
			if status == "damaged" {
				state, err := policies.Read(ctx, r.Engine.Lifecycle)
				if err != nil {
					t.Fatal(err)
				}
				root, _ := r.Locations.Path("tasks")
				for _, assessment := range state.Assessments {
					if err := os.Remove(filepath.Join(root, "native-results", value.String(assessment.Reference["file"]))); err != nil {
						t.Fatal(err)
					}
				}
			}
			if status == "stale" {
				raw = actionWrite(t, "protected.go", "different")
			}
			_, err = write.Execute(ctx, raw)
			if status == "not_applicable" {
				if err != nil {
					t.Fatal("attributed current negative applicability did not release effect", err)
				}
				return
			}
			if err == nil {
				t.Fatal("unknown/forged/stale assessment or semantic acceptance granted permission", status)
			}
			if status == "applicable" {
				if permitActionQuestions(t, r) != 1 {
					t.Fatal("applicable semantic assessment did not require human permission")
				}
				if _, err = write.Execute(ctx, raw); err != nil {
					t.Fatal("explicit permission failed", err)
				}
			} else if !strings.Contains(err.Error(), "semantic assessment required") {
				t.Fatal(err)
			}
		})
	}
}

func TestActionGateControllerBoundariesRecheckExactChangeScope(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"apply", "stage", "commit", "push", "ready"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, request := actionFixture(t, false)
			action := policies.Action{Boundary: boundary, Evidence: value.Hash([]byte("current-head-base-and-source")), Changes: []policies.Change{{Path: "protected.go", Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}}
			if err := r.CheckDecisionAction(ctx, request, action); err == nil {
				t.Fatal("missing gate", boundary)
			}
			if permitActionQuestions(t, r) != 1 {
				t.Fatal("missing scoped question")
			}
			if err := r.CheckDecisionAction(ctx, request, action); err != nil {
				t.Fatal("exact sourced answer not reused", err)
			}
			expanded := action
			expanded.Changes = append(append([]policies.Change{}, action.Changes...), policies.Change{Path: "new.go", Kind: "add", After: value.Hash([]byte("expanded")), AfterMode: 0644})
			if err := r.CheckDecisionAction(ctx, request, expanded); err == nil {
				t.Fatal("expanded paths reused stale answer", boundary)
			}
			action.Changes[0].AfterMode = 0700
			if err := r.CheckDecisionAction(ctx, request, action); err == nil {
				t.Fatal("mode movement reused answer", boundary)
			}
		})
	}
}

func TestActionGateActualSourceCallbackRenameDeleteModeAndExpansion(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"rename", "delete", "mode", "unrelated", "unknown", "partial"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			b, request, _ := validationFixture(t, "local")
			loc := b.Config.Locations
			p := policyFixture(t, loc, b.Repository, "regression_test.go", false)
			request.DecisionPolicies = p
			request.ID = tasks.ID()
			control := repairControl(t, loc, request.ID, p)
			r := &Runtime{Engine: &Engine{Config: b.Config, Repository: b.Repository, Lifecycle: control, PolicyDirectory: b.Directory}, Locations: loc, Repository: b.Repository, Directory: b.Directory, Validation: b}
			change := policies.Change{Path: "regression_test.go", Kind: kind, Before: value.Hash([]byte("selected regression test")), After: value.Hash([]byte("selected regression test")), BeforeMode: 0600, AfterMode: 0600}
			switch kind {
			case "rename":
				change.PreviousPath = change.Path
				change.Path = "renamed.go"
			case "delete":
				change.After = ""
				change.AfterMode = 0
			case "mode":
				change.AfterMode = 0700
			default:
				change.Kind = "modify"
				change.After = value.Hash([]byte("new"))
			}
			calls := 0
			op := ValidationOperation{ID: "source-effect", Revision: "exact-v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{change}, Execute: func(context.Context) (value.Map, error) {
				calls++
				path := filepath.Join(b.Directory, "regression_test.go")
				switch kind {
				case "rename":
					return value.Map{"kind": kind}, os.Rename(path, filepath.Join(b.Directory, "renamed.go"))
				case "delete":
					return value.Map{"kind": kind}, os.Remove(path)
				case "mode":
					return value.Map{"kind": kind}, os.Chmod(path, 0700)
				case "partial":
					return nil, os.WriteFile(filepath.Join(b.Directory, "unexpected.go"), []byte("partial foreign-compatible bytes"), 0600)
				default:
					return value.Map{"kind": kind}, os.WriteFile(path, []byte("new"), 0600)
				}
			}}
			if kind == "unknown" {
				op.Changes = nil
			}
			if kind == "unrelated" {
				request.DecisionPolicies = policyFixture(t, loc, b.Repository, "other.go", false)
				control = repairControl(t, loc, tasks.ID(), request.DecisionPolicies)
				r.Engine.Lifecycle = control
			}
			if kind == "partial" {
				op.Changes = []policies.Change{}
				request.DecisionPolicies = nil
			}
			b.Operations = []ValidationOperation{op}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			run := validationTool(t, tools, "run_validation")
			result, err := runValidation(run, op.ID)
			if kind == "partial" {
				if err == nil || calls != 1 || value.Obj(result)["effect_uncertain"] != true {
					t.Fatal("expanded effect did not retain uncertainty", result, err, calls)
				}
				// Restore visible tree only to prove that a changed input hash cannot erase
				// the earlier uncertain execution. This is an explicit fixture action.
				if err = os.Remove(filepath.Join(b.Directory, "unexpected.go")); err != nil {
					t.Fatal(err)
				}
				tools, err = r.RepositoryTools(true, request)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = runValidation(validationTool(t, tools, "run_validation"), op.ID); err == nil || calls != 1 {
					t.Fatal("uncertain source callback replayed", err, calls)
				}
				return
			}
			if kind == "unrelated" {
				if err != nil || calls != 1 {
					t.Fatal("unrelated planned callback blocked", result, err, calls)
				}
				return
			}
			if err == nil || calls != 0 {
				t.Fatal("gated callback entered before permission", kind, result, err, calls)
			}
			if kind == "unknown" {
				return
			}
			if permitActionQuestions(t, r) != 1 {
				t.Fatal("missing exact source-effect question")
			}
			if result, err = runValidation(run, op.ID); err != nil || calls != 1 {
				t.Fatal("permitted exact effect failed", kind, result, err, calls)
			}
		})
	}
}

func TestActionGatePausesDependentsReusesSiblingsAndWholeStop(t *testing.T) {
	t.Parallel()
	for _, whole := range []bool{false, true} {
		t.Run(map[bool]string{false: "scoped", true: "whole"}[whole], func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, leaf := actionFixture(t, false)
			p := leaf.DecisionPolicies
			if whole {
				p.Bindings[0].Policy.Scope = policies.Scope{}
				p.Bindings[0].Policy.StopWorkflow = true
			}
			leaf.ID = tasks.ID()
			r.Engine.Lifecycle = repairControl(t, r.Locations, leaf.ID, p)
			request := repairPlan(leaf.ID, []any{value.Map{"skill": "test:edit", "role": "implementation"}, value.Map{"skill": "test:dependent", "role": "reviewer"}, value.Map{"skill": "test:independent", "role": "reviewer"}})
			request.DecisionPolicies = p
			request.Inputs["task_bindings"] = value.Map{"0": value.Map{"paths": []any{"protected.go"}}, "1": value.Map{"paths": []any{"protected.go"}}, "2": value.Map{"paths": []any{"unrelated.go"}}}
			request.Inputs["task_dependencies"] = value.Map{"0": []any{}, "1": []any{"0"}, "2": []any{}}
			calls := map[string]int{}
			r.Engine.ExecutionIdentity = "same bounded tools"
			r.Engine.Freshness = func(context.Context, Request) (tasks.Capture, error) {
				return tasks.Capture{Fingerprint: "same captured source", Cacheable: true}, nil
			}
			r.Engine.Worker = workerFunc(func(ctx context.Context, child Request) (Outcome, error) {
				calls[child.Invocation.Skill]++
				if child.Invocation.Skill == "test:edit" {
					tools, err := r.RepositoryTools(true, child)
					if err != nil {
						return Outcome{}, err
					}
					if _, err = validationTool(t, tools, "write_file").Execute(ctx, actionWrite(t, "protected.go", "new")); err != nil {
						return Outcome{State: "blocked"}, err
					}
				}
				return complete(child, value.Map{"summary": "bounded work"}), nil
			})
			if out, err := r.Engine.Execute(ctx, request); err == nil || out.Complete {
				t.Fatal("missing action pause", out, err)
			}
			if whole {
				if len(calls) != 0 {
					t.Fatal("whole stop allowed sibling work", calls)
				}
				return
			}
			if calls["test:edit"] != 1 || calls["test:dependent"] != 0 || calls["test:independent"] != 1 {
				t.Fatal("affected dependency admission wrong", calls)
			}
			if permitActionQuestions(t, r) != 1 {
				t.Fatal("expected exactly one unresolved action")
			}
			if err := r.Engine.Lifecycle.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			ctx = tasks.WithContinuation(ctx, tasks.Continuation{Retry: true})
			if out, err := r.Engine.Execute(ctx, request); err != nil || !out.Complete {
				t.Fatal("explicit answer did not resume affected work", out, err)
			}
			if calls["test:edit"] != 2 || calls["test:dependent"] != 1 || calls["test:independent"] != 1 {
				t.Fatal("resume replayed completed sibling or skipped dependent", calls)
			}
		})
	}
}

func TestActionGateNewFileParentsAndForeignIndexStayPreserved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, request := actionFixture(t, false)
	request.DecisionPolicies.Bindings[0].Policy.Scope.Paths[0].Path = "new/nested/source.go"
	request.ID = tasks.ID()
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, request.DecisionPolicies)
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "protected.go"}} {
		if _, err := tasks.Git(ctx, r.Directory, args...); err != nil {
			t.Fatal(err)
		}
	}
	staged, err := tasks.Git(ctx, r.Directory, "diff", "--cached", "--binary")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "protected.go"), []byte("foreign unstaged bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "foreign-untracked"), []byte("foreign untracked bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	tools, err := r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	write := validationTool(t, tools, "write_file")
	raw := json.RawMessage(`{"path":"new/nested/source.go","content":"new source","expected_sha256":""}`)
	if _, err = write.Execute(ctx, raw); err == nil {
		t.Fatal("new expanded path bypassed gate")
	}
	if _, err = os.Stat(filepath.Join(r.Directory, "new")); !os.IsNotExist(err) {
		t.Fatal("gate created directory before permission", err)
	}
	permitActionQuestions(t, r)
	if _, err = write.Execute(ctx, raw); err != nil {
		t.Fatal("permitted creation failed", err)
	}
	after, err := tasks.Git(ctx, r.Directory, "diff", "--cached", "--binary")
	if err != nil || string(after) != string(staged) {
		t.Fatal("foreign index changed", err)
	}
	data, _ := os.ReadFile(filepath.Join(r.Directory, "protected.go"))
	if string(data) != "foreign unstaged bytes" {
		t.Fatal("foreign dirty bytes changed")
	}
	data, _ = os.ReadFile(filepath.Join(r.Directory, "foreign-untracked"))
	if string(data) != "foreign untracked bytes" {
		t.Fatal("foreign untracked bytes changed")
	}
}

func TestActionGateActualSuggestionDispatchRequiresCurrentSourcedPermit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, request := dismissalWorkflow(t)
	request.Inputs["action"] = "suggestion-dismiss"
	p := policyFixture(t, r.Locations, r.Repository, "tests/integration/_schema.py", false)
	request.ID = tasks.ID()
	request.DecisionPolicies = p
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, p)
	out, err := r.Engine.Execute(ctx, request)
	if err == nil || out.Complete || r.Web.(*workflowFinding).writes != 0 {
		t.Fatal("suggestion dispatch escaped gate", out, err)
	}
	if permitActionQuestions(t, r) != 1 {
		t.Fatal("missing sourced publication question")
	}
	if err = r.Engine.Lifecycle.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	ctx = tasks.WithContinuation(ctx, tasks.Continuation{Retry: true})
	out, err = r.Engine.Execute(ctx, request)
	if err != nil || !out.Complete || r.Web.(*workflowFinding).writes != 1 {
		t.Fatal("current sourced permission failed at actual dispatch", out, err)
	}
	// A changed payload cannot turn the retained permit into a second send.
	request.Inputs["reason"] = "A different reason needs explicit permission"
	if out, err = r.Engine.Execute(ctx, request); err == nil || out.Complete || r.Web.(*workflowFinding).writes != 1 {
		t.Fatal("changed publication payload reused old permission", out, err)
	}
}

func TestActionGateDerivesModifiedContentDespiteModeLabel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, request := actionFixture(t, false)
	request.DecisionPolicies.Bindings[0].Policy.Scope.ChangeKinds = []string{"modify"}
	request.ID = tasks.ID()
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, request.DecisionPolicies)
	action := policies.Action{Boundary: "apply", Changes: []policies.Change{{Path: "protected.go", Kind: "mode", Before: value.Hash([]byte("old")), After: value.Hash([]byte("different content")), BeforeMode: 0600, AfterMode: 0700}}, Evidence: value.Hash([]byte("current exact effect"))}
	if err := r.CheckDecisionAction(ctx, request, action); err == nil {
		t.Fatal("mode label concealed modified content from deterministic rule")
	}
}

func TestActionGateEquivalentSiblingAnswersDoNotDuplicateDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, request := actionFixture(t, false)
	action := policies.Action{Boundary: "apply", Changes: []policies.Change{{Path: "protected.go", Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}, Evidence: value.Hash([]byte("same current effect"))}
	first := request
	first.ID += "/first"
	second := request
	second.ID += "/second"
	if err := r.CheckDecisionAction(ctx, first, action); err == nil {
		t.Fatal("missing first gate")
	}
	if err := r.CheckDecisionAction(ctx, second, action); err == nil {
		t.Fatal("missing sibling gate")
	}
	if permitActionQuestions(t, r) != 1 {
		t.Fatal("equivalent scoped effects duplicated unresolved decision")
	}
	if err := r.CheckDecisionAction(ctx, second, action); err != nil {
		t.Fatal("applicable sibling answer was not reused", err)
	}
}

func TestActionGateSourceCallbackRetainsUnexpectedIndexEffect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b, request, _ := validationFixture(t, "local")
	for _, args := range [][]string{{"init", "--quiet"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "Base"}, {"add", "regression_test.go"}} {
		if _, err := tasks.Git(ctx, b.Directory, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(b.Directory, "foreign-untracked"), []byte("foreign bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := tasks.Git(ctx, b.Directory, "diff", "--cached", "--binary")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	op := ValidationOperation{ID: "source-index-effect", Revision: "fixture-v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{}, Execute: func(ctx context.Context) (value.Map, error) {
		calls++
		_, err := tasks.Git(ctx, b.Directory, "add", "foreign-untracked")
		return value.Map{"callback": "index changed unexpectedly"}, err
	}}
	b.Operations = []ValidationOperation{op}
	r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config}, Validation: b}
	tools, err := r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
	if err == nil || calls != 1 || value.Obj(result)["effect_uncertain"] != true {
		t.Fatal("unexpected index effect was accepted", result, err, calls)
	}
	after, err := tasks.Git(ctx, b.Directory, "diff", "--cached", "--binary")
	if err != nil || string(after) == string(before) {
		t.Fatal("observed index effect was silently rolled back", err)
	}
	tools, err = r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(validationTool(t, tools, "run_validation"), op.ID); err == nil || calls != 1 {
		t.Fatal("uncertain index effect replayed", err, calls)
	}
	preserved, err := tasks.Git(ctx, b.Directory, "diff", "--cached", "--binary")
	if err != nil || string(preserved) != string(after) {
		t.Fatal("replay denial changed observed index state", err)
	}
}
