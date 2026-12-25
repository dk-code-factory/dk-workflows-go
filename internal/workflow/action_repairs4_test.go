package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestActionGateUnknownSourcePermitAndSemanticProofStayRestrictive(t *testing.T) {
	t.Parallel()
	for _, semantic := range []bool{false, true} {
		t.Run(fmt.Sprint(semantic), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			b, request, _ := validationFixture(t, "local")
			p := policyFixture(t, b.Config.Locations, b.Repository, "regression_test.go", false)
			if semantic {
				p.Bindings[0].Policy.Scope.Semantic = "changes authentication behavior"
			}
			request.ID = tasks.ID()
			request.DecisionPolicies = p
			control := repairControl(t, b.Config.Locations, request.ID, p)
			if err := control.Admit(ctx, "unknown-source-effect"); err != nil {
				t.Fatal(err)
			}
			r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config, Repository: b.Repository, PolicyDirectory: b.Directory, Lifecycle: control}, Validation: b}
			calls := 0
			op := ValidationOperation{ID: "unknown-source", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Execute: func(context.Context) (value.Map, error) {
				calls++
				return nil, os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("unapproved unknown bytes"), 0600)
			}}
			b.Operations = []ValidationOperation{op}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			run := validationTool(t, tools, "run_validation")
			if _, err = runValidation(run, op.ID); err == nil || calls != 0 {
				t.Fatal("unknown plan entered before permission", err, calls)
			}
			if permitActionQuestions(t, &r) != 1 {
				t.Fatal("missing generic sourced question")
			}
			if semantic {
				before, err := sourceEffectTree(ctx, b.Directory)
				if err != nil {
					t.Fatal(err)
				}
				index, err := sourceIndexEvidence(ctx, b.Directory)
				if err != nil {
					t.Fatal(err)
				}
				action := policies.Action{Boundary: "apply", Changes: nil, Evidence: value.MustDigest(value.Map{"recipe": validationRecipe(op), "tree": before, "index": index, "routes": value.Map{}})}
				assessmentWorker(&r, nil, false)
				if _, err = r.AssessDecisionAction(ctx, request, action, map[string]string{}, "user-gate", false); err != nil {
					t.Fatal("fixture could not retain attributed generic negative evidence", err)
				}
			}
			if _, err = runValidation(run, op.ID); err == nil || calls != 0 || !strings.Contains(err.Error(), "exact source-effect plan required") {
				t.Fatal("generic answer/evidence authorized unknown actual bytes", err, calls)
			}
			bytes, _ := os.ReadFile(filepath.Join(b.Directory, "regression_test.go"))
			if string(bytes) != "selected regression test" {
				t.Fatal("unknown callback mutated protected bytes")
			}
			state, err := policies.Read(ctx, control)
			if err != nil || len(state.Questions) != 1 {
				t.Fatal(state, err)
			}
			for _, q := range state.Questions {
				if q.Answer == nil || !q.Answer.Permit {
					t.Fatal("generic answer was discarded", q)
				}
			}
		})
	}
}

func TestActionGateRuntimePostAuthorityIsDurablyUncertain(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"permission", "head", "base", "target", "closed", "merged", "deleted", "unavailable", "workspace", "allowed"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			b, request, _ := validationFixture(t, "local")
			f := &externalFixture{}
			r := externalRuntime(t, f)
			r.Directory = b.Directory
			b.Repository = r.Repository
			profile, err := b.Config.Validation(b.Repository, "", request.Validation)
			if err != nil {
				t.Fatal(err)
			}
			request.ValidationProfile = &profile
			r.Validation = b
			request, err = r.RefreshStageContext(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			var w *gitstate.Workspace
			var workspaceInfo gitstate.WorkspaceInfo
			if event == "workspace" {
				w, workspaceInfo, _ = workflowWorkspace(t)
			}
			calls := 0
			op := ValidationOperation{ID: "post-runtime-authority", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{{Path: "regression_test.go", Kind: "modify", Before: value.Hash([]byte("selected regression test")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}, Execute: func(context.Context) (value.Map, error) {
				calls++
				if err := os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("new"), 0600); err != nil {
					return nil, err
				}
				if event == "workspace" {
					if err := os.WriteFile(filepath.Join(workspaceInfo.Directory, "foreign"), []byte("foreign bytes"), 0600); err != nil {
						return nil, err
					}
					r.Workspace = w
				} else if event != "allowed" {
					f.event = event
				}
				return value.Map{"applied": true}, nil
			}}
			b.Operations = []ValidationOperation{op}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			result, runErr := runValidation(validationTool(t, tools, "run_validation"), op.ID)
			store, err := tasks.New(b.Config.Locations, b.Repository, r.PR, b.Directory)
			if err != nil {
				t.Fatal(err)
			}
			status, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
			receipt := value.Obj(status["receipt"])
			if err != nil || calls != 1 || value.Obj(receipt["callback_receipt"])["applied"] != true {
				t.Fatal("lost callback receipt/accounting", status, err, calls)
			}
			if event == "allowed" {
				if runErr != nil || receipt["effect_uncertain"] != false || receipt["authority_current"] != true {
					t.Fatal("successful authority observation falsely uncertain", result, runErr, receipt)
				}
				return
			}
			observation := value.Obj(receipt["runtime_observation"])
			if runErr == nil || value.Obj(result)["effect_uncertain"] != true || receipt["effect_uncertain"] != true || receipt["authority_current"] != false {
				t.Fatal("Runtime failure not included before durable terminal", event, result, runErr, receipt)
			}
			if event == "workspace" {
				if observation["workspace_current"] != false {
					t.Fatal("missing workspace observation", observation)
				}
				foreign, _ := os.ReadFile(filepath.Join(workspaceInfo.Directory, "foreign"))
				if string(foreign) != "foreign bytes" {
					t.Fatal("foreign workspace bytes rolled back")
				}
			} else if observation["lifecycle_current"] != false || value.Obj(observation["lifecycle"])["code"] == nil {
				t.Fatal("missing lifecycle disposition", observation)
			}
			bytes, _ := os.ReadFile(filepath.Join(b.Directory, "regression_test.go"))
			if string(bytes) != "new" {
				t.Fatal("applied source was rolled back")
			}
			f.event = ""
			r.Workspace = nil
			if err = os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("selected regression test"), 0600); err != nil {
				t.Fatal(err)
			}
			tools, err = r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = runValidation(validationTool(t, tools, "run_validation"), op.ID); err == nil || calls != 1 {
				t.Fatal("restored authority/source replayed unresolved effect", err, calls)
			}
			again, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
			if err != nil || !value.Equal(status, again) {
				t.Fatal("original uncertainty receipt changed", again, err)
			}
		})
	}
}

func TestActionGateAlternatePolicyResourceAliasAtSDKAndCallback(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"sdk", "callback"} {
		for _, kind := range []string{"file", "missing", "directory", "glob", "wildcard-prefix", "glob-missing", "excluded", "distinct", "rename-old", "rename-new", "movement"} {
			if boundary == "sdk" && strings.HasPrefix(kind, "rename-") {
				continue
			}
			t.Run(boundary+"/"+kind, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				b, request, _ := validationFixture(t, "local")
				for _, dir := range []string{"protected", "other", "docs", "unrelated"} {
					if err := os.Mkdir(filepath.Join(b.Directory, dir), 0755); err != nil {
						t.Fatal(err)
					}
				}
				for _, dir := range []string{"protected", "other", "docs", "unrelated"} {
					for _, name := range []string{"file.go", "safe.go"} {
						if err := os.WriteFile(filepath.Join(b.Directory, dir, name), []byte("old"), 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				if err := os.Symlink("protected", filepath.Join(b.Directory, "aliasA")); err != nil {
					t.Fatal(err)
				}
				target := "protected"
				if kind == "distinct" {
					target = "other"
				}
				if err := os.Symlink(target, filepath.Join(b.Directory, "aliasB")); err != nil {
					t.Fatal(err)
				}
				selector := decisions.Selector{Kind: "file", Path: "aliasA/file.go"}
				switch kind {
				case "missing":
					selector.Path = "aliasA/new.go"
				case "directory", "excluded":
					selector = decisions.Selector{Kind: "directory", Path: "aliasA"}
				case "glob", "glob-missing":
					selector = decisions.Selector{Kind: "glob", Path: "aliasA/*.go"}
				case "wildcard-prefix":
					selector = decisions.Selector{Kind: "glob", Path: "alias*/file.go"}
				case "rename-new":
					selector.Path = "aliasA/new.go"
				}
				source := policies.Source{Kind: "request", Quote: "Ask before editing the named protected source"}
				policy := policies.Policy{ID: "resource-gate", Source: source, Instruction: source.Quote, Interpretation: "structured", Scope: policies.Scope{Paths: []decisions.Selector{selector}}}
				if kind == "excluded" {
					policy.Scope.Exclusions = []decisions.Selector{{Kind: "file", Path: "aliasA/safe.go"}}
				}
				p, err := (policies.Resolver{Locations: b.Config.Locations, Repository: b.Repository, Directory: b.Directory}).Admit(source.Quote, policies.Admission{Policies: []policies.Policy{policy}})
				if err != nil {
					t.Fatal(err)
				}
				request.ID = tasks.ID()
				request.DecisionPolicies = p
				control := repairControl(t, b.Config.Locations, request.ID, p)
				if err = control.Admit(ctx, "resource-alias-gate"); err != nil {
					t.Fatal(err)
				}
				r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config, Repository: b.Repository, PolicyDirectory: b.Directory, Lifecycle: control}, Validation: b}
				path := "aliasB/file.go"
				expected := value.Hash([]byte("old"))
				if kind == "missing" || kind == "glob-missing" {
					path = "aliasB/new.go"
					expected = ""
				}
				if kind == "excluded" {
					path = "aliasB/safe.go"
				}
				calls := 0
				change := policies.Change{Path: path, Kind: "modify", Before: expected, After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}
				if expected == "" {
					change.Kind = "add"
					change.BeforeMode = 0
				}
				if kind == "rename-old" {
					change.Path = "docs/new.go"
					change.PreviousPath = "aliasB/file.go"
					change.Kind = "rename"
				}
				if kind == "rename-new" {
					change.Path = "aliasB/new.go"
					change.PreviousPath = "docs/file.go"
					change.Kind = "rename"
				}
				op := ValidationOperation{ID: "alternate-alias", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"aliasB"}, Changes: []policies.Change{change}, Execute: func(context.Context) (value.Map, error) {
					calls++
					if change.Kind == "rename" {
						if err := os.Rename(filepath.Join(b.Directory, change.PreviousPath), filepath.Join(b.Directory, change.Path)); err != nil {
							return nil, err
						}
					}
					return value.Map{"exact": true}, os.WriteFile(filepath.Join(b.Directory, change.Path), []byte("new"), 0600)
				}}
				var execute func() (any, error)
				deliver := func() {
					t.Helper()
					if boundary == "callback" {
						b.Operations = []ValidationOperation{op}
						tools, err := r.RepositoryTools(true, request)
						if err != nil {
							t.Fatal(err)
						}
						tool := validationTool(t, tools, "run_validation")
						execute = func() (any, error) { return runValidation(tool, op.ID) }
					} else {
						r.Validation = nil
						worker := &SDKWorker{Config: b.Config, Directory: b.Directory, Repository: b.Repository, Model: "gpt-fixture", ToolsContext: func(ctx context.Context, prepared Request) ([]agents.Tool, error) {
							return r.RepositoryToolsContext(ctx, true, prepared)
						}}
						r.Engine.Worker = worker
						prepared, err := r.Engine.prepareLeaf(ctx, request)
						if err != nil {
							t.Fatal(err)
						}
						cfg, _, err := worker.Prepare(ctx, prepared)
						if err != nil {
							t.Fatal(err)
						}
						tool := validationTool(t, cfg.Tools, "write_file")
						raw, _ := json.Marshal(value.Map{"path": path, "content": "new", "expected_sha256": expected})
						execute = func() (any, error) {
							result, err := tool.Execute(ctx, raw)
							if err == nil {
								calls++
							}
							return result, err
						}
					}
				}
				deliver()
				result, err := execute()
				allowed := kind == "excluded" || kind == "distinct"
				if allowed {
					if err != nil || calls != 1 {
						t.Fatal("unrelated/excluded resource was gated", result, err, calls)
					}
					return
				}
				if err == nil || calls != 0 {
					t.Fatal("alternate policy alias bypassed human gate", boundary, kind, result, err, calls)
				}
				actualOld := "protected/file.go"
				if kind == "missing" || kind == "glob-missing" || kind == "rename-new" {
					if _, e := os.Stat(filepath.Join(b.Directory, "protected/new.go")); !os.IsNotExist(e) {
						t.Fatal("gated destination exists", e)
					}
				} else {
					bytes, _ := os.ReadFile(filepath.Join(b.Directory, actualOld))
					if string(bytes) != "old" {
						t.Fatal("protected resource already mutated")
					}
				}
				if permitActionQuestions(t, &r) != 1 {
					t.Fatal("missing sourced resource-identity question")
				}
				if kind == "movement" {
					if err = os.Remove(filepath.Join(b.Directory, "aliasA")); err != nil {
						t.Fatal(err)
					}
					if err = os.Symlink("other", filepath.Join(b.Directory, "aliasA")); err != nil {
						t.Fatal(err)
					}
					if _, err = execute(); err == nil || calls != 0 {
						t.Fatal("policy-route movement reused old permit", err, calls)
					}
					// Fresh delivery/restart still retains the accepted protected identity.
					deliver()
					if _, err = execute(); err == nil || calls != 0 {
						t.Fatal("fresh delivery silently dropped accepted resource gate", err, calls)
					}
					r.Validation = nil // the unrelated edit does not request the alias callback catalog
					unrelated := request
					paths := []string{"unrelated/file.go"}
					unrelated.Binding = &StageBinding{Paths: &paths}
					tools, err := r.RepositoryTools(true, unrelated)
					if err != nil {
						t.Fatal(err)
					}
					raw, _ := json.Marshal(value.Map{"path": "unrelated/file.go", "content": "new", "expected_sha256": value.Hash([]byte("old"))})
					if _, err = validationTool(t, tools, "write_file").Execute(ctx, raw); err != nil {
						t.Fatal("unrelated scoped work was stopped by policy route movement", err)
					}
					state, err := policies.Read(ctx, control)
					if err != nil {
						t.Fatal(err)
					}
					if len(state.Resources) != 1 {
						t.Fatal("accepted resource pin was lost", state)
					}
					return
				}
				result, err = execute()
				if err != nil || calls != 1 || value.Obj(result)["effect_uncertain"] == true {
					t.Fatal("exact sourced permission did not enable compatible alias", boundary, kind, result, err, calls)
				}
				if boundary == "callback" {
					store, err := b.executionStore()
					if err != nil {
						t.Fatal(err)
					}
					status, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
					if err != nil || value.Obj(status["receipt"])["effect_uncertain"] != false {
						t.Fatal("permitted physical proof was not clean", status, err)
					}
				}
			})
		}
	}
}

func TestActionGateResourceProofMovementPreservesNativeAssessment(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, request := actionFixture(t, true)
	for _, name := range []string{"protected", "other"} {
		if err := os.Mkdir(filepath.Join(r.Directory, name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.Directory, name, "file.go"), []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"aliasA", "aliasB"} {
		if err := os.Symlink("protected", filepath.Join(r.Directory, name)); err != nil {
			t.Fatal(err)
		}
	}
	// A new valid accepted fixture, rather than replacing the original control.
	request.ID = tasks.ID()
	request.DecisionPolicies.Bindings[0].Policy.Scope.Paths = []decisions.Selector{{Kind: "file", Path: "aliasA/file.go"}}
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, request.DecisionPolicies)
	if err := r.Engine.Lifecycle.Admit(ctx, "resource-proof"); err != nil {
		t.Fatal(err)
	}
	assessmentCalls := 0
	assessmentWorker(r, func(_ Request, inputs value.Map) error {
		assessmentCalls++
		resource := value.Obj(value.Obj(inputs["policy"])["resource_scope"])
		if value.Obj(resource["routes"])["aliasA/file.go"] != "protected/file.go" {
			return fmt.Errorf("missing independent policy resource identity: %v", resource)
		}
		return nil
	}, false)
	assessment, err := r.AssessWrite(ctx, request, "aliasB/file.go", "new", value.Hash([]byte("old")), "user-gate", false)
	if err != nil || assessment == nil || assessmentCalls != 1 {
		t.Fatal("current resource assessment failed", assessment, err, assessmentCalls)
	}
	state, err := policies.Read(ctx, r.Engine.Lifecycle)
	if err != nil || len(state.Assessments) != 1 {
		t.Fatal(state, err)
	}
	tools, err := r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = validationTool(t, tools, "write_file").Execute(ctx, actionWrite(t, "aliasB/file.go", "new")); err != nil {
		t.Fatal("current independent resource proof was not consumable", err)
	}
	// Restore this fixture's source explicitly, so only policy-route movement
	// distinguishes the next identical proposed edit from the permitted one.
	if err = os.WriteFile(filepath.Join(r.Directory, "protected/file.go"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(r.Directory, "aliasA")); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("other", filepath.Join(r.Directory, "aliasA")); err != nil {
		t.Fatal(err)
	}
	if _, err = validationTool(t, tools, "write_file").Execute(ctx, actionWrite(t, "aliasB/file.go", "new")); err == nil {
		t.Fatal("changed policy route reused independent negative assessment")
	}
	if _, err = r.AssessWrite(ctx, request, "aliasB/file.go", "new", value.Hash([]byte("old")), "user-gate", false); err == nil || assessmentCalls != 1 {
		t.Fatal("fresh delivery dropped accepted route or reset native task", err, assessmentCalls)
	}
	after, err := policies.Read(ctx, r.Engine.Lifecycle)
	if err != nil || !value.Equal(state, after) {
		t.Fatal("original assessment/resource proof changed", after, err)
	}
	bytes, _ := os.ReadFile(filepath.Join(r.Directory, "protected/file.go"))
	if string(bytes) != "old" {
		t.Fatal("stale semantic proof allowed source effect")
	}
}

func TestActionGateDamagedResourceStatePreservesOriginalAuthority(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"null", "new-version", "unknown-field", "unknown-scope-field", "unknown-selector-field", "lost-policy"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, request := actionFixture(t, false)
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			write := validationTool(t, tools, "write_file")
			if _, err = write.Execute(ctx, actionWrite(t, "protected.go", "new")); err == nil {
				t.Fatal("missing initial exact action question")
			}
			permitActionQuestions(t, r)
			var original value.Map
			if err = r.Engine.Lifecycle.PolicyControl(ctx, func(m value.Map) error {
				record := value.Obj(m["go_decision_policies"])
				resources := value.Obj(record["resources"])
				entry := value.Obj(resources["user-gate"])
				switch damage {
				case "null":
					record["resources"] = nil
				case "new-version":
					entry["version"] = 2
				case "unknown-field":
					entry["future_authority"] = "retain me"
				case "unknown-scope-field":
					value.Obj(value.List(entry["scopes"])[0])["future_scope"] = "retain me"
				case "unknown-selector-field":
					scope := value.Obj(value.List(entry["scopes"])[0])
					value.Obj(value.List(scope["paths"])[0])["future_selector"] = "retain me"
				case "lost-policy":
					resources["foreign-policy"] = entry
				}
				original = value.Obj(value.Clone(m))
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err = write.Execute(ctx, actionWrite(t, "protected.go", "new")); err == nil {
				t.Fatal("damaged/newer resource authority permitted effect")
			}
			fresh, deliverErr := r.RepositoryTools(true, request)
			if deliverErr == nil {
				if _, err = validationTool(t, fresh, "write_file").Execute(ctx, actionWrite(t, "protected.go", "new")); err == nil {
					t.Fatal("fresh delivery repaired damaged accepted history")
				}
			}
			if err = r.Engine.Lifecycle.PolicyControl(ctx, func(m value.Map) error {
				if !value.Equal(m, original) {
					return fmt.Errorf("damaged resources/original answer/history overwritten")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			bytes, _ := os.ReadFile(filepath.Join(r.Directory, "protected.go"))
			if string(bytes) != "old" {
				t.Fatal("pre-entry failure changed bytes")
			}
		})
	}
}

func TestActionGateUnavailablePolicyResourceRespectsDisjointMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"review", "implementation"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, request := actionFixture(t, false)
			if err := os.Symlink(t.TempDir(), filepath.Join(r.Directory, "outside")); err != nil {
				t.Fatal(err)
			}
			request.ID = tasks.ID()
			request.DecisionPolicies.Bindings[0].Policy.Scope.Paths = []decisions.Selector{{Kind: "file", Path: "outside/file.go"}}
			request.DecisionPolicies.Bindings[0].Policy.Scope.Modes = []string{mode}
			r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, request.DecisionPolicies)
			if err := r.Engine.Lifecycle.Admit(ctx, "unavailable-resource"); err != nil {
				t.Fatal(err)
			}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			_, err = validationTool(t, tools, "write_file").Execute(ctx, actionWrite(t, "protected.go", "new"))
			if mode == "review" && err != nil {
				t.Fatal("unconsumed review route poisoned implementation work", err)
			}
			if mode == "implementation" && err == nil {
				t.Fatal("unknown applicable route was treated as known unrelated")
			}
			bytes, _ := os.ReadFile(filepath.Join(r.Directory, "protected.go"))
			if (mode == "review" && string(bytes) != "new") || (mode == "implementation" && string(bytes) != "old") {
				t.Fatal("incorrect before-effect disposition", string(bytes))
			}
			state, err := policies.Read(ctx, r.Engine.Lifecycle)
			if err != nil || len(state.Resources) != 0 {
				t.Fatal("unavailable selector manufactured resource evidence", state, err)
			}
		})
	}
}
