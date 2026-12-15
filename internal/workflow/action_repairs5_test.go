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
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func repair5AliasFixture(t *testing.T, multi bool) (*Runtime, Request) {
	t.Helper()
	b, request, _ := validationFixture(t, "local")
	for _, dir := range []string{"protected", "other"} {
		if err := os.Mkdir(filepath.Join(b.Directory, dir), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(b.Directory, dir, "file.go"), []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, alias := range []string{"aliasA", "aliasB"} {
		if err := os.Symlink("protected", filepath.Join(b.Directory, alias)); err != nil {
			t.Fatal(err)
		}
	}
	p := policyFixture(t, b.Config.Locations, b.Repository, "aliasA/file.go", false)
	p.Bindings[0].Policy.Scope.ChangeKinds = []string{"modify", "behavior"}
	if multi {
		second := p.Bindings[0]
		second.Policy.ID = "second-gate"
		second.Policy.Scope.ChangeKinds = nil
		p.Bindings = append(p.Bindings, second)
	}
	request.ID = tasks.ID()
	request.DecisionPolicies = p
	control := repairControl(t, b.Config.Locations, request.ID, p)
	if err := control.Admit(context.Background(), "repair5"); err != nil {
		t.Fatal(err)
	}
	return &Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Validation: b, Engine: &Engine{Config: b.Config, Repository: b.Repository, PolicyDirectory: b.Directory, Lifecycle: control}}, request
}

// Delivery exercises the configured SDK handoff, rather than a detached gate.
func repair5SDKWrite(t *testing.T, ctx context.Context, r *Runtime, request Request) agents.Tool {
	t.Helper()
	cfg, err := repair5SDKPrepare(ctx, r, request)
	if err != nil {
		t.Fatal(err)
	}
	return validationTool(t, cfg.Tools, "write_file")
}

func repair5SDKPrepare(ctx context.Context, r *Runtime, request Request) (agents.AgentConfig, error) {
	worker := &SDKWorker{Config: r.Engine.Config, Directory: r.Directory, Repository: r.Repository, Model: "gpt-fixture", ToolsContext: func(ctx context.Context, request Request) ([]agents.Tool, error) {
		return r.RepositoryToolsContext(ctx, true, request)
	}}
	prepared, err := r.Engine.prepareLeaf(ctx, request)
	if err != nil {
		return agents.AgentConfig{}, err
	}
	cfg, _, err := worker.Prepare(ctx, prepared)
	return cfg, err
}

func repair5CallbackAssessment(t *testing.T, ctx context.Context, r *Runtime, request Request, op ValidationOperation) *policies.Assessment {
	t.Helper()
	before, err := sourceEffectTree(ctx, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	index, err := sourceIndexEvidence(ctx, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveDeclaredEffects(ctx, r.Directory, request, op.Changes)
	if err != nil {
		t.Fatal(err)
	}
	action := policies.Action{Boundary: "apply", Changes: resolved.Gated, Evidence: value.MustDigest(value.Map{"recipe": validationRecipe(op), "tree": before, "index": index, "routes": resolved.Routes})}
	proposed := map[string]string{}
	for _, c := range resolved.Gated {
		proposed[c.Path] = "new"
	}
	a, err := r.AssessDecisionAction(ctx, request, action, proposed, "user-gate", false)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestActionGateResourceStructuralMatchCannotBeSemanticallyWaived(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"sdk", "callback"} {
		for _, spelling := range []string{"protected/file.go", "aliasB/file.go", "aliasA/file.go"} {
			t.Run(boundary+"/"+spelling, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				r, request := repair5AliasFixture(t, false)
				nativeCalls := 0
				assessmentWorker(r, func(Request, value.Map) error { nativeCalls++; return nil }, false)
				calls := 0
				var execute func() (any, error)
				if boundary == "sdk" {
					if _, err := r.AssessWrite(ctx, request, spelling, "new", value.Hash([]byte("old")), "user-gate", false); err != nil {
						t.Fatal(err)
					}
					r.Validation = nil
					tool := repair5SDKWrite(t, ctx, r, request)
					execute = func() (any, error) {
						v, err := tool.Execute(ctx, actionWrite(t, spelling, "new"))
						if err == nil {
							calls++
						}
						return v, err
					}
				} else {
					op := ValidationOperation{ID: "structural-alias", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{spelling}, Changes: []policies.Change{{Path: spelling, Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}, Execute: func(context.Context) (value.Map, error) {
						calls++
						return value.Map{"exact": true}, os.WriteFile(filepath.Join(r.Directory, spelling), []byte("new"), 0600)
					}}
					r.Validation.Operations = []ValidationOperation{op}
					repair5CallbackAssessment(t, ctx, r, request, op)
					tools, err := r.RepositoryToolsContext(ctx, true, request)
					if err != nil {
						t.Fatal(err)
					}
					run := validationTool(t, tools, "run_validation")
					execute = func() (any, error) { return runValidation(run, op.ID) }
				}
				state, err := policies.Read(ctx, r.Engine.Lifecycle)
				if err != nil || len(state.Assessments) != 1 || nativeCalls != 1 {
					t.Fatal(state, err, nativeCalls)
				}
				for _, a := range state.Assessments {
					if a.Applicability != "not_applicable" {
						t.Fatal("fixture did not produce independent negative proof", a)
					}
				}
				if _, err = execute(); err == nil || calls != 0 || !strings.Contains(err.Error(), "explicit action permission required") {
					t.Fatal("negative proof waived deterministic resource match", err, calls)
				}
				bytes, _ := os.ReadFile(filepath.Join(r.Directory, "protected/file.go"))
				if string(bytes) != "old" {
					t.Fatal("forbidden effect occurred")
				}
				if permitActionQuestions(t, r) != 1 {
					t.Fatal("missing exact human gate")
				}
				result, err := execute()
				if err != nil || calls != 1 || nativeCalls != 1 || value.Obj(result)["effect_uncertain"] == true {
					t.Fatal("exact permit did not authorize compatible effect", result, err, calls, nativeCalls)
				}
			})
		}
	}
}

func TestActionGateLostEstablishedResourcePinsCannotBeReconstructed(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"sdk", "callback"} {
		for _, damage := range []string{"entry", "empty", "field", "entry-multi", "entry-multi-unanchored", "field-and-authority", "all-extension-unchanged-route", "new-authority", "null-authority", "lost-expected"} {
			t.Run(boundary+"/"+damage, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				r, request := repair5AliasFixture(t, strings.HasPrefix(damage, "entry-multi"))
				nativeCalls := 0
				assessmentWorker(r, func(Request, value.Map) error { nativeCalls++; return nil }, false)
				calls := 0
				var deliver func() func() (any, error)
				if boundary == "sdk" {
					if _, err := r.AssessWrite(ctx, request, "protected/file.go", "new", value.Hash([]byte("old")), "user-gate", false); err != nil {
						t.Fatal(err)
					}
					r.Validation = nil
					paths := []string{"protected/file.go"}
					request.Binding = &StageBinding{Paths: &paths}
					deliver = func() func() (any, error) {
						tool := repair5SDKWrite(t, ctx, r, request)
						return func() (any, error) {
							v, err := tool.Execute(ctx, actionWrite(t, "protected/file.go", "new"))
							if err == nil {
								calls++
							}
							return v, err
						}
					}
				} else {
					op := ValidationOperation{ID: "lost-pin", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"protected/file.go"}, Changes: []policies.Change{{Path: "protected/file.go", Kind: "modify", Before: value.Hash([]byte("old")), After: value.Hash([]byte("new")), BeforeMode: 0600, AfterMode: 0600}}, Execute: func(context.Context) (value.Map, error) {
						calls++
						return nil, os.WriteFile(filepath.Join(r.Directory, "protected/file.go"), []byte("new"), 0600)
					}}
					r.Validation.Operations = []ValidationOperation{op}
					repair5CallbackAssessment(t, ctx, r, request, op)
					deliver = func() func() (any, error) {
						tools, err := r.RepositoryToolsContext(ctx, true, request)
						if err != nil {
							t.Fatal(err)
						}
						run := validationTool(t, tools, "run_validation")
						return func() (any, error) { return runValidation(run, op.ID) }
					}
				}
				old := deliver()
				if _, err := old(); err == nil || calls != 0 {
					t.Fatal("missing established human question", err, calls)
				}
				expectedQuestions := 1
				if strings.HasPrefix(damage, "entry-multi") {
					expectedQuestions = 2
				}
				if permitActionQuestions(t, r) != expectedQuestions {
					t.Fatal("missing established permits")
				}
				var partial value.Map
				if err := r.Engine.Lifecycle.PolicyControl(ctx, func(m value.Map) error {
					record := value.Obj(m["go_decision_policies"])
					switch damage {
					case "entry", "entry-multi", "entry-multi-unanchored":
						delete(value.Obj(record["resources"]), "user-gate")
						if damage == "entry-multi-unanchored" {
							delete(record, "resource_authority")
						}
					case "empty":
						record["resources"] = value.Map{}
					case "field":
						delete(record, "resources")
					case "new-authority":
						value.Obj(record["resource_authority"])["version"] = 2
					case "null-authority":
						record["resource_authority"] = nil
					case "lost-expected":
						value.Obj(record["resource_authority"])["pins"] = value.Map{}
					case "field-and-authority", "all-extension-unchanged-route":
						delete(record, "resources")
						delete(record, "resource_authority")
					}
					partial = value.Obj(value.Clone(m))
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if damage != "all-extension-unchanged-route" {
					if err := os.Remove(filepath.Join(r.Directory, "aliasA")); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink("other", filepath.Join(r.Directory, "aliasA")); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := old(); err == nil || calls != 0 {
					t.Fatal("delivered capability ignored lost evidence", err, calls)
				}
				// Reopen the same durable control, preserving the accepted task/native identity.
				reopened, err := tasks.OpenWorkflow(r.Locations, request.ID, "")
				if err != nil {
					t.Fatal(err)
				}
				r.Engine.Lifecycle = reopened
				// Initial preparation may itself reject damaged authority; otherwise the
				// freshly delivered operation must reject before callback/mutation.
				if boundary == "sdk" {
					cfg, err := repair5SDKPrepare(ctx, r, request)
					if err == nil {
						_, err = validationTool(t, cfg.Tools, "write_file").Execute(ctx, actionWrite(t, "protected/file.go", "new"))
					}
					if err == nil {
						t.Fatal("fresh SDK delivery reconstructed lost pin")
					}
				} else {
					fresh := deliver()
					if _, err = fresh(); err == nil || calls != 0 {
						t.Fatal("fresh callback delivery reconstructed lost pin", err, calls)
					}
				}
				if _, err := r.AssessWrite(ctx, request, "protected/file.go", "new", value.Hash([]byte("old")), "user-gate", false); err == nil || nativeCalls != 1 {
					t.Fatal("lost evidence reset native admission", err, nativeCalls)
				}
				if err := reopened.PolicyControl(ctx, func(m value.Map) error {
					if !value.Equal(m, partial) {
						return fmt.Errorf("partial accepted state/permits/native references were rewritten")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				bytes, _ := os.ReadFile(filepath.Join(r.Directory, "protected/file.go"))
				if string(bytes) != "old" || calls != 0 {
					t.Fatal("partial recovery applied source effect", string(bytes), calls)
				}
			})
		}
	}
}

func TestActionGateMissingGlobPrefixAllowsUnrelatedAndExactPermittedCreation(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"sdk", "callback"} {
		for _, prefix := range []string{"future", "future/nested"} {
			t.Run(boundary+"/"+prefix, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				b, request, _ := validationFixture(t, "local")
				if err := os.WriteFile(filepath.Join(b.Directory, "unrelated.go"), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
				p := policyFixture(t, b.Config.Locations, b.Repository, prefix+"/new.go", false)
				p.Bindings[0].Policy.Scope.Paths = []decisions.Selector{{Kind: "glob", Path: prefix + "/*.go"}}
				request.ID = tasks.ID()
				request.DecisionPolicies = p
				control := repairControl(t, b.Config.Locations, request.ID, p)
				if err := control.Admit(ctx, "missing-prefix"); err != nil {
					t.Fatal(err)
				}
				r := &Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config, Repository: b.Repository, PolicyDirectory: b.Directory, Lifecycle: control}}
				nativeCalls := 0
				assessmentWorker(r, func(Request, value.Map) error { nativeCalls++; return nil }, false)
				unrelated := request
				paths := []string{"unrelated.go"}
				unrelated.Binding = &StageBinding{Paths: &paths}
				tool := repair5SDKWrite(t, ctx, r, unrelated)
				if _, err := tool.Execute(ctx, actionWrite(t, "unrelated.go", "new")); err != nil {
					t.Fatal("known missing glob prefix poisoned unrelated work", err)
				}
				state, err := policies.Read(ctx, control)
				if err != nil || len(state.Questions) != 0 || nativeCalls != 0 || len(state.Resources) != 1 {
					t.Fatal("unrelated work asked semantic/human question or lost route proof", state, err, nativeCalls)
				}
				accepted := value.Clone(state.Resources)
				calls := 0
				var execute func() (any, error)
				path := prefix + "/new.go"
				if boundary == "sdk" {
					write := repair5SDKWrite(t, ctx, r, request)
					raw, _ := json.Marshal(value.Map{"path": path, "content": "new", "expected_sha256": ""})
					execute = func() (any, error) {
						v, err := write.Execute(ctx, raw)
						if err == nil {
							calls++
						}
						return v, err
					}
				} else {
					op := ValidationOperation{ID: "new-glob-prefix", Revision: "v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Paths: []string{"unrelated.go"}, Changes: []policies.Change{{Path: path, Kind: "add", After: value.Hash([]byte("new")), AfterMode: 0644}}, Execute: func(context.Context) (value.Map, error) {
						calls++
						if err := os.MkdirAll(filepath.Join(b.Directory, prefix), 0755); err != nil {
							return nil, err
						}
						return value.Map{"exact": true}, os.WriteFile(filepath.Join(b.Directory, path), []byte("new"), 0644)
					}}
					b.Operations = []ValidationOperation{op}
					r.Validation = b
					tools, err := r.RepositoryToolsContext(ctx, true, request)
					if err != nil {
						t.Fatal(err)
					}
					run := validationTool(t, tools, "run_validation")
					execute = func() (any, error) { return runValidation(run, op.ID) }
				}
				if _, err := execute(); err == nil || calls != 0 || !strings.Contains(err.Error(), "explicit action permission required") {
					t.Fatal("matching missing-prefix addition did not reach binding question", err, calls)
				}
				if _, err := os.Lstat(filepath.Join(b.Directory, "future")); !os.IsNotExist(err) {
					t.Fatal("parent created before exact permission", err)
				}
				if permitActionQuestions(t, r) != 1 {
					t.Fatal("missing exact addition question")
				}
				result, err := execute()
				if err != nil || calls != 1 || nativeCalls != 0 || value.Obj(result)["effect_uncertain"] == true {
					t.Fatal("exact permitted new glob parent/file did not complete cleanly", result, err, calls, nativeCalls)
				}
				after, err := policies.Read(ctx, control)
				if err != nil || !value.Equal(accepted, value.Clone(after.Resources)) {
					t.Fatal("ordinary parent creation changed selector route identity", after, err)
				}
				bytes, _ := os.ReadFile(filepath.Join(b.Directory, path))
				if string(bytes) != "new" {
					t.Fatal("missing permitted addition")
				}
			})
		}
	}
}

func TestActionGateSavedPreferenceDisjointModesDoNotConsumeUnavailableRoutes(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"unchanged-review", "changed-review", "broadened", "unknown"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			b, request, _ := validationFixture(t, "local")
			b.Repository = "remote:github.com/o/r"
			profile, err := b.Config.Validation(b.Repository, "", request.Validation)
			if err != nil {
				t.Fatal(err)
			}
			request.ValidationProfile = &profile
			if err := os.WriteFile(filepath.Join(b.Directory, "unrelated.go"), []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), filepath.Join(b.Directory, "outside")); err != nil {
				t.Fatal(err)
			}
			store, err := preferences.New(b.Config.Locations, b.Directory, b.Repository)
			if err != nil {
				t.Fatal(err)
			}
			record := value.Map{"id": "review-resource", "owner": value.Map{"type": "user"}, "prompt": "Ask before review changes", "applies_to": []any{"review"}, "scope": value.Map{"include": []any{value.Map{"type": "file", "path": "outside/file.go"}}}}
			save := func(records []any) {
				t.Helper()
				p, err := store.Prepare(value.Map{"upsert": records})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = store.Commit(ctx, p); err != nil {
					t.Fatal(err)
				}
			}
			save([]any{record})
			policy := policies.Policy{ID: "review-resource", Source: policies.Source{Kind: "preference", ID: "review-resource", Quote: "Ask before review changes"}, Instruction: "Ask before review changes", Interpretation: "structured"}
			p, err := (policies.Resolver{Locations: b.Config.Locations, Repository: b.Repository, Directory: b.Directory}).Admit("original", policies.Admission{Policies: []policies.Policy{policy}})
			if err != nil {
				t.Fatal(err)
			}
			request.ID = tasks.ID()
			request.DecisionPolicies = p
			control := repairControl(t, b.Config.Locations, request.ID, p)
			if err = control.Admit(ctx, "saved-disjoint-mode"); err != nil {
				t.Fatal(err)
			}
			r := &Runtime{Directory: b.Directory, Repository: b.Repository, Locations: b.Config.Locations, Engine: &Engine{Config: b.Config, Repository: b.Repository, PolicyDirectory: b.Directory, Lifecycle: control}}
			// Capture unavailable-route admission before later source changes as well.
			old, err := r.RepositoryToolsContext(ctx, true, request)
			if err != nil {
				t.Fatal(err)
			}
			switch source {
			case "changed-review":
				record["prompt"] = "Ask before review changes; retained review scope"
				save([]any{record})
			case "broadened":
				record["applies_to"] = []any{"implementation"}
				save([]any{record})
			case "unknown":
				proposal, err := store.Prepare(value.Map{"remove": []any{"review-resource"}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = store.Commit(ctx, proposal); err != nil {
					t.Fatal(err)
				}
			}
			tools, err := r.RepositoryToolsContext(ctx, true, request)
			if err != nil {
				t.Fatal(err)
			}
			allowed := source == "unchanged-review" || source == "changed-review"
			for _, catalog := range [][]agents.Tool{old, tools} {
				_, err = validationTool(t, catalog, "write_file").Execute(ctx, actionWrite(t, "unrelated.go", "new"))
				if allowed {
					if err != nil {
						t.Fatal("both disjoint preference modes consumed failed route", source, err)
					}
					if err = os.WriteFile(filepath.Join(b.Directory, "unrelated.go"), []byte("old"), 0600); err != nil {
						t.Fatal(err)
					}
				} else if err == nil {
					t.Fatal("broadened/unknown preference was treated as disjoint", source)
				}
			}
			state, err := policies.Read(ctx, control)
			if err != nil || len(state.Resources) != 0 || len(state.Questions) != 0 || len(state.Assessments) != 0 {
				t.Fatal("unavailable route fabricated scope/permission evidence", state, err)
			}
			outside, _ := os.ReadDir(filepath.Join(b.Directory, "outside"))
			if len(outside) != 0 {
				t.Fatal("source tool wrote outside checkout")
			}
		})
	}
}

func TestProjectExecutionLegacyDirectoryFingerprintAndSourceOnlyModeProof(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	directory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(directory, "sub", "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "sub", "nested", "file.go"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	legacy := tasks.SelectedSources{Resources: value.Map{"sub": value.Map{"kind": "directory"}, "sub/nested": value.Map{"kind": "directory"}, "sub/nested/file.go": value.Map{"kind": "file", "sha256": value.Hash([]byte("old")), "mode": uint32(0600)}}, Routes: value.Map{"sub/nested/file.go": "sub/nested/file.go"}, Files: []string{"sub/nested/file.go"}, Missing: []string{}}
	ordinary, err := projectInputTree(ctx, directory)
	if err != nil || !value.Equal(ordinary, legacy) || value.MustDigest(ordinary) != value.MustDigest(legacy) {
		t.Fatal("ordinary tree differs from canonical legacy directory shape/fingerprint", ordinary, err)
	}
	// Broad validation really consumes this shape; do not infer a runtime upgrade
	// failure from a representation comparison alone.
	op := ValidationOperation{ID: "legacy-tree", Revision: "v1", Kind: BroadSuite, Effect: ValidationReadOnly, Paths: legacy.Files, project: true}
	source, err := validationSources(ctx, directory, op)
	if err != nil {
		t.Fatal(err)
	}
	originalSource := value.MustDigest(source)
	if originalSource != value.MustDigest(validationEvidence{SelectedSources: legacy}) {
		t.Fatal("broad validation source changed legacy canonical fingerprint", source)
	}
	for _, target := range []string{".", "sub/nested"} {
		for _, bit := range []os.FileMode{0, os.ModeSticky, os.ModeSetgid, os.ModeSetuid} {
			name := fmt.Sprintf("%s/%o", target, uint32(bit))
			t.Run(name, func(t *testing.T) {
				path := filepath.Join(directory, target)
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				originalMode := info.Mode()
				defer os.Chmod(path, originalMode)
				before, err := sourceEffectTree(ctx, directory)
				if err != nil {
					t.Fatal(err)
				}
				mode := os.FileMode(0700) | bit
				if target == "." {
					mode = 0755 | bit
				}
				if err = os.Chmod(path, mode); err != nil {
					t.Fatal(err)
				}
				observed, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if observed.Mode()&bit != bit {
					t.Skip("filesystem does not preserve requested special bit")
				}
				after, err := sourceEffectTree(ctx, directory)
				if err != nil || value.MustDigest(before) == value.MustDigest(after) {
					t.Fatal("source-only proof omitted current directory mode", err)
				}
				generic, err := projectInputTree(ctx, directory)
				if err != nil || value.MustDigest(generic) != value.MustDigest(legacy) {
					t.Fatal("effect-only modes changed legacy ordinary fingerprint", generic, err)
				}
				currentSource, err := validationSources(ctx, directory, op)
				if err != nil || value.MustDigest(currentSource) != originalSource {
					t.Fatal("effect-only modes changed broad validation input fingerprint", currentSource, err)
				}
			})
		}
	}
}
