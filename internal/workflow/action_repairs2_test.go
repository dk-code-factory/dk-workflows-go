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
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestActionGateProjectedAssessmentThroughActualEngineSDKWrite(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{false, true} {
		for _, moved := range []bool{false, true} {
			t.Run(fmt.Sprintf("empty=%v/moved=%v", empty, moved), func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				r, request := actionFixture(t, true)
				keys := []string{"requirements"}
				if empty {
					keys = []string{}
				}
				paths := []string{"protected.go"}
				request.Binding = &StageBinding{Paths: &paths, Inputs: &keys}
				request.Inputs = value.Map{"requirements": "selected requirement", "secret": "hidden original"}
				if empty {
					request.Role = ""
					request.Invocation.Role = "implementation"
				}
				original := value.Clone(request.Inputs)
				assessments := 0
				assessmentWorker(r, func(_ Request, inputs value.Map) error { assessments++; return nil }, false)
				assessment, err := r.AssessWrite(ctx, request, "protected.go", "new", value.Hash([]byte("old")), "user-gate", false)
				if err != nil {
					t.Fatal(err)
				}
				editing := request
				editing.Inputs = value.Merge(request.Inputs, value.Map{"secret": "changed but unselected"})
				if moved {
					editing.Inputs["requirements"] = "changed selected requirement"
				}
				writes := 0
				writer := &SDKWorker{Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, Model: "gpt-fixture", ToolsContext: func(ctx context.Context, prepared Request) ([]agents.Tool, error) {
					return r.RepositoryToolsContext(ctx, true, prepared)
				}}
				writer.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
					payload, err := value.Object([]byte(native.Prompt))
					if err != nil {
						return agents.Response{}, err
					}
					inputs := value.Obj(payload["inputs"])
					if inputs["secret"] != nil || empty && inputs["requirements"] != nil {
						return agents.Response{}, fmt.Errorf("editing delivery broadened selection: %v", inputs)
					}
					found := false
					for _, tool := range native.Agent.Tools {
						if tool.Name == "write_file" {
							found = true
							_, err = tool.Execute(ctx, actionWrite(t, "protected.go", "new"))
							if err != nil {
								return agents.Response{}, err
							}
							writes++
						}
					}
					if !found {
						return agents.Response{}, fmt.Errorf("actual editing SDK did not receive broker")
					}
					return agents.Response{Text: completionFixtureJSON(`{"complete":true,"findings":[],"evidence":[],"summary":"applied exact selected edit"}`)}, nil
				})
				r.Engine.Worker = writer
				// leaf invokes the same prepareLeaf/bindStageInputs path as enabled Engine
				// execution, then executes the configured SDK backend and its delivered tool.
				out, err := r.Engine.leaf(ctx, editing)
				if moved && !empty {
					if err == nil || writes != 0 || !strings.Contains(err.Error(), "semantic assessment required") {
						t.Fatal("changed selected evidence consumed old proof", out, err, writes)
					}
				} else if err != nil || !out.Complete || writes != 1 {
					t.Fatal("unchanged selected edit did not consume assessment", out, err, writes)
				}
				if assessments != 1 || !value.Equal(request.Inputs, original) || !value.Equal(request.Binding.Inputs, &keys) {
					t.Fatal("assessment repeated or original request changed", assessments, request)
				}
				if _, err = tasks.ValidateNativeReceipt(ctx, r.Locations, assessment.Assignment, assessment.Reference); err != nil {
					t.Fatal("editing consumption replaced original semantic receipt", err)
				}
			})
		}
	}
}

func TestActionGateSourceCallbackRootModeIsDurablyUncertain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b, request, _ := validationFixture(t, "local")
	if err := os.Chmod(b.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	legacyBefore, err := projectInputTree(ctx, b.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := legacyBefore.Resources["."]; exists {
		t.Fatal("root observation changed project/native tree format")
	}
	calls := 0
	op := ValidationOperation{ID: "root-mode-effect", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: []policies.Change{{Path: "regression_test.go", Kind: "modify", Before: value.Hash([]byte("selected regression test")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}, Execute: func(context.Context) (value.Map, error) {
		calls++
		if err := os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("new"), 0600); err != nil {
			return nil, err
		}
		return value.Map{"exact_file": "applied"}, os.Chmod(b.Directory, 0755)
	}}
	recipe := validationRecipe(op)
	b.Operations = []ValidationOperation{op}
	r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config}, Validation: b}
	tools, err := r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
	if err == nil || calls != 1 || value.Obj(result)["effect_uncertain"] != true {
		t.Fatal("root chmod falsely recorded clean", result, err, calls)
	}
	info, err := os.Stat(b.Directory)
	if err != nil || info.Mode().Perm() != 0755 {
		t.Fatal("observed root mode rolled back", info, err)
	}
	bytes, err := os.ReadFile(filepath.Join(b.Directory, "regression_test.go"))
	if err != nil || string(bytes) != "new" {
		t.Fatal("observed file rolled back", err)
	}
	store, err := b.executionStore()
	if err != nil {
		t.Fatal(err)
	}
	status, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
	if err != nil || value.Obj(status["receipt"])["effect_uncertain"] != true {
		t.Fatal("root mode uncertainty not durable", status, err)
	}
	// Only the fixture restores visible state. The journal remains authoritative.
	if err = os.Chmod(b.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("selected regression test"), 0600); err != nil {
		t.Fatal(err)
	}
	legacyAfter, err := projectInputTree(ctx, b.Directory)
	if err != nil || !value.Equal(legacyBefore, legacyAfter) || recipe != validationRecipe(op) {
		t.Fatal("legacy project observations/recipe changed", err)
	}
	tools, err = r.RepositoryTools(true, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(validationTool(t, tools, "run_validation"), op.ID); err == nil || calls != 1 {
		t.Fatal("restored root/source replayed callback", err, calls)
	}
	again, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
	if err != nil || !value.Equal(status, again) {
		t.Fatal("original uncertainty receipt rewritten", again, err)
	}
}

func TestActionGateValidationAndSetupFailureDurablyPreventReplay(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"validation", "guidance"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			b, request, _ := validationFixture(t, "local")
			configPath, err := b.Config.ScopePath(b.Repository)
			if err != nil {
				t.Fatal(err)
			}
			originalConfig := value.Map{"extensions": value.Map{"foreign": "preserved"}}
			if err = storage.Write(configPath, originalConfig); err != nil {
				t.Fatal(err)
			}
			configBytes, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			guidancePath := filepath.Join(b.Directory, "AGENTS.md")
			if err = os.WriteFile(guidancePath, []byte("Original selected validation guidance"), 0600); err != nil {
				t.Fatal(err)
			}
			changes := []policies.Change{{Path: "regression_test.go", Kind: "modify", Before: value.Hash([]byte("selected regression test")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}
			if change == "guidance" {
				changes = append(changes, policies.Change{Path: "AGENTS.md", Kind: "modify", Before: value.Hash([]byte("Original selected validation guidance")), After: value.Hash([]byte("Changed selected validation guidance")), BeforeMode: 0600, AfterMode: 0600})
			}
			calls := 0
			op := ValidationOperation{ID: "post-authority", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: changes, Execute: func(context.Context) (value.Map, error) {
				calls++
				if err := os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("new"), 0600); err != nil {
					return nil, err
				}
				if change == "validation" {
					return value.Map{"exact": "applied"}, storage.Write(configPath, value.Map{"extensions": value.Map{"foreign": "preserved"}, "validation": value.Map{"constraints": []any{"no_local_broad"}}})
				}
				return value.Map{"exact": "applied"}, os.WriteFile(guidancePath, []byte("Changed selected validation guidance"), 0600)
			}}
			b.Operations = []ValidationOperation{op}
			r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config}, Validation: b}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
			if err == nil || calls != 1 || value.Obj(result)["effect_uncertain"] != true {
				t.Fatal("post-validation/setup failure returned success", result, err, calls)
			}
			store, err := b.executionStore()
			if err != nil {
				t.Fatal(err)
			}
			status, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
			receipt := value.Obj(status["receipt"])
			if err != nil || receipt["effect_uncertain"] != true || receipt["authority_current"] != false || value.Obj(receipt["callback_receipt"])["exact"] != "applied" {
				t.Fatal("durable authority disposition differs from returned uncertainty", status, err)
			}
			if receipt["before"] == receipt["after"] || receipt["index_before"] == nil || receipt["index_after"] == nil {
				t.Fatal("lost exact observed proof", receipt)
			}
			if err = storage.Atomic(configPath, configBytes); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(guidancePath, []byte("Original selected validation guidance"), 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("selected regression test"), 0600); err != nil {
				t.Fatal(err)
			}
			tools, err = r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = runValidation(validationTool(t, tools, "run_validation"), op.ID); err == nil || calls != 1 {
				t.Fatal("restored source/config/setup replayed callback", err, calls)
			}
			again, err := store.ProjectExecutionStatus(ctx, request.ID, op.ID)
			if err != nil || !value.Equal(status, again) {
				t.Fatal("original receipt rewritten", again, err)
			}
		})
	}
}

func TestActionGateSemanticPolicyKeepsKnownStructuralExclusions(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"add-mismatch", "modify-match", "unknown-kind", "mixed-kinds", "whole-stop"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, request := actionFixture(t, false)
			if err := os.Mkdir(filepath.Join(r.Directory, "auth"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.Directory, "auth/existing.go"), []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			policy := request.DecisionPolicies.Bindings[0].Policy
			policy.Scope = policies.Scope{Paths: []decisions.Selector{{Kind: "directory", Path: "auth"}}, ChangeKinds: []string{"modify"}, Semantic: "changes authentication behavior"}
			switch kind {
			case "unknown-kind":
				policy.Scope.ChangeKinds = []string{"behavior"}
			case "mixed-kinds":
				policy.Scope.ChangeKinds = []string{"modify", "behavior"}
			case "whole-stop":
				policy.StopWorkflow = true
				policy.Scope = policies.Scope{}
			}
			p, err := r.policyResolver().Admit(policy.Source.Quote, policies.Admission{Policies: []policies.Policy{policy}})
			if err != nil {
				t.Fatal(err)
			}
			request.DecisionPolicies = p
			request.ID = tasks.ID()
			r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, p)
			if err = r.Engine.Lifecycle.Admit(ctx, "structural-policy"); err != nil {
				t.Fatal(err)
			}
			assessments := 0
			r.Engine.Worker = workerFunc(func(context.Context, Request) (Outcome, error) {
				assessments++
				return Outcome{}, fmt.Errorf("unexpected independent work")
			})
			writer := &SDKWorker{Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, ToolsContext: func(ctx context.Context, request Request) ([]agents.Tool, error) {
				return r.RepositoryToolsContext(ctx, true, request)
			}}
			prepared, err := r.Engine.prepareLeaf(ctx, request)
			if kind == "whole-stop" {
				if err == nil {
					t.Fatal("whole stop bypassed preparation")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			cfg, _, err := writer.Prepare(ctx, prepared)
			if err != nil {
				t.Fatal(err)
			}
			path, expected := "auth/new.go", ""
			if kind == "modify-match" {
				path = "auth/existing.go"
				expected = value.Hash([]byte("old"))
			}
			raw, _ := json.Marshal(value.Map{"path": path, "content": "new", "expected_sha256": expected})
			_, err = validationTool(t, cfg.Tools, "write_file").Execute(ctx, raw)
			if kind == "add-mismatch" {
				if err != nil || assessments != 0 {
					t.Fatal("known structural exclusion required semantic work", err, assessments)
				}
				bytes, _ := os.ReadFile(filepath.Join(r.Directory, path))
				if string(bytes) != "new" {
					t.Fatal("excluded edit was not applied")
				}
			} else if err == nil || !strings.Contains(err.Error(), "semantic assessment required") {
				t.Fatal("matching or unknown semantic condition waived gate", err)
			}
		})
	}
}

func TestActionGateSemanticStructuralAssociationAtSourceCallback(t *testing.T) {
	t.Parallel()
	for _, effect := range []string{"associated-mismatch", "mode-hidden-modify", "rename-new-hidden-modify", "rename-old-hidden-modify", "rename-unchanged", "unknown-plan"} {
		t.Run(effect, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			b, request, _ := validationFixture(t, "local")
			for _, dir := range []string{"auth", "docs"} {
				if err := os.Mkdir(filepath.Join(b.Directory, dir), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(b.Directory, dir, "old.go"), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			source := policies.Source{Kind: "request", Quote: "Ask before changes to authentication behavior"}
			policy := policies.Policy{ID: "structural-semantic", Source: source, Instruction: source.Quote, Interpretation: "structured", Scope: policies.Scope{Paths: []decisions.Selector{{Kind: "directory", Path: "auth"}}, ChangeKinds: []string{"modify"}, Semantic: "changes authentication behavior"}}
			resolver := policies.Resolver{Locations: b.Config.Locations, Repository: b.Repository, Directory: b.Directory}
			p, err := resolver.Admit(source.Quote, policies.Admission{Policies: []policies.Policy{policy}})
			if err != nil {
				t.Fatal(err)
			}
			request.ID = tasks.ID()
			request.DecisionPolicies = p
			control := repairControl(t, b.Config.Locations, request.ID, p)
			if err = control.Admit(ctx, "associated-structural-scope"); err != nil {
				t.Fatal(err)
			}
			old, newHash := value.Hash([]byte("old")), value.Hash([]byte("new"))
			changes := []policies.Change{{Path: "auth/old.go", Kind: "mode", Before: old, After: newHash, BeforeMode: 0600, AfterMode: 0700}}
			switch effect {
			case "associated-mismatch":
				changes = []policies.Change{{Path: "auth/new.go", Kind: "add", After: newHash, AfterMode: 0600}, {Path: "docs/old.go", Kind: "modify", Before: old, After: newHash, BeforeMode: 0600, AfterMode: 0600}}
			case "rename-new-hidden-modify":
				changes = []policies.Change{{Path: "auth/new.go", PreviousPath: "docs/old.go", Kind: "rename", Before: old, After: newHash, BeforeMode: 0600, AfterMode: 0600}}
			case "rename-old-hidden-modify":
				changes = []policies.Change{{Path: "docs/new.go", PreviousPath: "auth/old.go", Kind: "rename", Before: old, After: newHash, BeforeMode: 0600, AfterMode: 0600}}
			case "rename-unchanged":
				changes = []policies.Change{{Path: "auth/new.go", PreviousPath: "auth/old.go", Kind: "rename", Before: old, After: old, BeforeMode: 0600, AfterMode: 0600}}
			case "unknown-plan":
				changes = nil
			}
			calls := 0
			op := ValidationOperation{ID: "structural-association", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"regression_test.go"}, Changes: changes, Execute: func(context.Context) (value.Map, error) {
				calls++
				for _, c := range changes {
					if c.Kind == "rename" {
						if err := os.Rename(filepath.Join(b.Directory, c.PreviousPath), filepath.Join(b.Directory, c.Path)); err != nil {
							return nil, err
						}
					}
					content := "new"
					if effect == "rename-unchanged" {
						content = "old"
					}
					if err := os.WriteFile(filepath.Join(b.Directory, c.Path), []byte(content), os.FileMode(c.AfterMode)); err != nil {
						return nil, err
					}
				}
				return value.Map{"exact": true}, nil
			}}
			b.Operations = []ValidationOperation{op}
			r := Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config, Lifecycle: control}, Validation: b}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			result, err := runValidation(validationTool(t, tools, "run_validation"), op.ID)
			allowed := effect == "associated-mismatch" || effect == "rename-unchanged"
			if allowed {
				if err != nil || calls != 1 || value.Obj(result)["exact"] != true {
					t.Fatal("known path/kind exclusion did not permit exact effect", result, err, calls)
				}
			} else if err == nil || calls != 0 || !strings.Contains(err.Error(), map[bool]string{true: "exact source-effect plan required", false: "semantic assessment required"}[effect == "unknown-plan"]) {
				t.Fatal("unknown or concealed structural match bypassed gate", effect, result, err, calls)
			}
		})
	}
}
