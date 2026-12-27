package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// Each call rebuilds the bound Runtime/Engine/managed preparation, retaining only
// durable task/workspace state and the original native start allowances.
func productionSiblingRunner(t *testing.T, f *implementationFixture) func(Request, []fileEffect) (Outcome, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	return productionSiblingRunnerContext(t, f, ctx)
}
func productionSiblingRunnerContext(t *testing.T, f *implementationFixture, ctx context.Context) func(Request, []fileEffect) (Outcome, error) {
	t.Helper()
	head, err := tasks.Git(ctx, f.directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Git(ctx, f.directory, "rev-parse", "--verify", "main^{commit}"); err != nil {
		if _, err = tasks.Git(ctx, f.directory, "branch", "main", strings.TrimSpace(string(head))); err != nil {
			t.Fatal(err)
		}
	}
	api := (&issueAlternativeFixture{tip: strings.TrimSpace(string(head)), bound: true}).api()
	f.sdk.Repository = f.runtime.Repository
	backend := f.sdk.Backend
	f.sdk.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
		f.nativeCalls++
		at := strings.IndexByte(native.Prompt, '{')
		if at < 0 {
			return agents.Response{}, errors.New("missing actual assignment prompt")
		}
		payload, err := value.Object([]byte(native.Prompt[at:]))
		if err != nil {
			return agents.Response{}, err
		}
		role := value.String(payload["role"])
		if strings.HasPrefix(role, "repository-decision-") {
			report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{}, "summary": "offline bounded repository decision fixture"}
			switch role {
			case "repository-decision-plan-areas":
				report["areas"] = []any{}
			case "repository-decision-discover", "repository-decision-maintenance":
				report["candidates"] = []any{}
				report["boundaries"], report["questions"] = []any{}, []any{}
			case "repository-decision-semantic-search":
				report["matched_ids"] = []any{}
			}
			raw, _ := value.Canonical(report)
			return agents.Response{Text: string(raw)}, nil
		}
		return backend.Run(ctx, native, nil)
	})
	return func(request Request, effects []fileEffect) (Outcome, error) {
		f.effects = effects
		runtime := *f.runtime
		f.runtime = &runtime
		e := &Engine{Repository: runtime.Repository, Workspace: f.workspace, Config: config.Loader{Locations: f.loc}}
		runtime.Engine, runtime.API = e, api
		runtime.DecisionWorker = &DecisionInvestigator{Base: f.sdk, Locations: f.loc, Directory: f.directory, API: api, Start: tasks.StartOptions{Run: "same-sibling-run", Cycle: "same-sibling-cycle"}}
		runtime.Bind()
		definition := LeafDefinition{Store: f.store, Directory: f.directory, Repository: runtime.Repository, Config: e.Config, Refresh: runtime.RefreshConsumedContext, Execution: func(request Request) (value.Map, error) {
			return f.sdk.ExecutionIdentity(request, "implementation-offline-fixture-v1"), nil
		}}
		managed := *f.managed
		// The backend is the same in-memory SDK fixture created above. Retain its
		// explicit immutable runtime resource through rebuilt preparations too;
		// public LeafDefinition.Spec still captures the actual executable.
		managed.Spec = func(ctx context.Context, request Request) (value.Map, error) {
			return definition.spec(ctx, request, f.fixtureRuntime)
		}
		f.managed = &managed
		e.Worker = &managed
		return e.Execute(ctx, request)
	}
}

func siblingRequest(f *implementationFixture, id, path string) Request {
	request := f.request
	request.ID = id
	paths := []string{path}
	request.Binding = &StageBinding{Paths: &paths}
	return request
}

func TestManagedImplementationScopedSiblingReceiptsReuseOriginals(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	run := productionSiblingRunner(t, f)
	a, b := siblingRequest(f, "implementation-A", "modify.go"), siblingRequest(f, "implementation-B", "mode.go")
	first, err := run(a, []fileEffect{allImplementationEffects()[1]})
	if err != nil || !first.Complete {
		t.Fatal(first, err)
	}
	original, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	aKey := tasks.Key(f.store.Subject, a.ID, "dk-workflows-go:leaf", nil)
	aEntry := value.Clone(value.Obj(original["entries"])[aKey])
	if second, err := run(b, []fileEffect{allImplementationEffects()[4]}); err != nil || !second.Complete {
		t.Fatal(second, err)
	}
	accepted, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	paid := f.nativeCalls
	for i := 0; i < 3; i++ {
		out, err := run(a, nil)
		if err != nil || !out.Complete || !out.Reused || !value.Equal(out.NativeEvidence, first.NativeEvidence) || f.calls != 2 || f.nativeCalls != paid {
			t.Fatal("accepted disjoint sibling invalidated original", out, err, f.calls)
		}
		current, err := f.store.Read()
		if err != nil || !value.Equal(current, accepted) || !value.Equal(value.Obj(current["entries"])[aKey], aEntry) {
			t.Fatal("sibling reuse changed original/native/effect/allowance state", current, err)
		}
		if _, err = f.workspace.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

}

func TestManagedImplementationScopedSiblingProofRejectsForeignAndAffected(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"empty-directory", "index", "missing-task-step", "missing-workspace-receipt", "unresolved", "overlapping-mode", "selected-decision", "selected-knowledge"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			run := productionSiblingRunner(t, f)
			a, b := siblingRequest(f, "implementation-A", "modify.go"), siblingRequest(f, "implementation-B", "mode.go")
			first, err := run(a, []fileEffect{allImplementationEffects()[1]})
			if err != nil || !first.Complete {
				t.Fatal(first, err)
			}
			effect := allImplementationEffects()[4]
			if damage == "overlapping-mode" {
				effect.Path = "modify.go"
				effect.Expected = value.Hash([]byte("after\n"))
				b = siblingRequest(f, b.ID, "modify.go")
			}
			if damage == "unresolved" {
				effect = allImplementationEffects()[3]
				paths := []string{"rename.go", "renamed.go"}
				b.Binding = &StageBinding{Paths: &paths}
				f.fault = func(point string) error {
					if point == "during-rename" {
						return errors.New("partial sibling rename")
					}
					return nil
				}
			}
			second, err := run(b, []fileEffect{effect})
			if damage == "unresolved" {
				if err == nil || second.Complete {
					t.Fatal(second, err)
				}
			} else if err != nil || !second.Complete {
				t.Fatal(second, err)
			}
			f.fault = nil
			switch damage {
			case "empty-directory":
				if err = os.Mkdir(filepath.Join(f.directory, "foreign-empty"), 0700); err != nil {
					t.Fatal(err)
				}
			case "index":
				if _, err = tasks.Git(context.Background(), f.directory, "add", "modify.go"); err != nil {
					t.Fatal(err)
				}
			case "missing-task-step":
				manifest, err := f.store.Read()
				if err != nil {
					t.Fatal(err)
				}
				delete(value.Obj(manifest["entries"]), tasks.Key(f.store.Subject, b.ID, "dk-workflows-go:leaf", nil))
				if err = storage.Write(filepath.Join(f.store.Root, "manifest.json"), manifest); err != nil {
					t.Fatal(err)
				}
			case "missing-workspace-receipt":
				record, err := storage.Read(filepath.Join(filepath.Dir(f.directory), "workspace.json"))
				if err != nil {
					t.Fatal(err)
				}
				if err = os.Remove(filepath.Join(filepath.Dir(f.directory), "receipts", value.String(record["receipt"])+".json")); err != nil {
					t.Fatal(err)
				}
			case "selected-decision", "selected-knowledge":
				store, err := f.runtime.decisionStore()
				if err != nil {
					t.Fatal(err)
				}
				if damage == "selected-knowledge" {
					saveWorkflowKnowledge(t, store, workflowKnowledge(t, store, "affected-A", "modify.go"))
					break
				}
				if _, err = store.Capture(context.Background(), decisions.Source{ID: "affected-A", Kind: "user", Author: "user:fixture", CheckedAt: "2026-12-15T00:00:00Z"}, []byte("Preserve callback order")); err != nil {
					t.Fatal(err)
				}
				decision := decisions.Decision{ID: "affected-A", Revision: 1, Constraint: "Preserve callback order", Rationale: "Callers observe order", UnsafeSimplification: "Swap callbacks", Consequence: "Wrong callback result", Scope: decisions.Scope{Statement: "A selected file", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "file", Path: "modify.go"}}}}}, Status: "provisional", Sources: []string{"affected-A"}, DiscoveredAt: "2026-12-15T00:00:00Z"}
				if _, err = store.PutDecision(context.Background(), "", decision); err != nil {
					t.Fatal(err)
				}
				if _, err = store.Update(context.Background(), "", func(c *decisions.Catalog) error { c.Coverage.Candidates[decision.ID] = "accepted"; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			out, err := run(a, nil)
			if err == nil || out.Complete || f.calls != 2 {
				t.Fatal("unsafe/affected sibling proof accepted or replayed A", damage, out, err, f.calls)
			}
			if damage == "empty-directory" {
				if _, err = os.Stat(filepath.Join(f.directory, "foreign-empty")); err != nil {
					t.Fatal("foreign directory removed", err)
				}
			}
			if damage == "unresolved" {
				for _, path := range []string{"rename.go", "renamed.go"} {
					if _, err = os.Stat(filepath.Join(f.directory, path)); err != nil {
						t.Fatal("partial sibling endpoint removed", path, err)
					}
				}
			}
		})
	}
}

func TestManagedImplementationActiveScopedSiblingAdvancesBeforeNextEffect(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	run := productionSiblingRunner(t, f)
	a, b := siblingRequest(f, "implementation-A", "modify.go"), siblingRequest(f, "implementation-B", "mode.go")
	next := fileEffect{Kind: "modify", Path: "modify.go", Expected: value.Hash([]byte("after\n")), ExpectedMode: 0644, Content: "continued\n", Mode: 0644}
	inserted := false
	f.beforeEffect = func(ctx context.Context, native agents.Request, tool agents.Tool, effect fileEffect) error {
		if inserted || effect.Expected != next.Expected {
			return nil
		}
		inserted = true
		out, err := run(b, []fileEffect{allImplementationEffects()[4]})
		if err != nil || !out.Complete {
			return errors.Join(err, errors.New("independent B did not complete between A effects"))
		}

		return nil
	}
	out, err := run(a, []fileEffect{allImplementationEffects()[1], next})
	if err != nil || !out.Complete || !inserted || f.calls != 2 {
		t.Fatal("active A did not advance cumulative owned baseline", out, err, inserted, f.calls)
	}
	rows, err := f.store.SourceEdits(tasks.Key(f.store.Subject, a.ID, "dk-workflows-go:leaf", nil))
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	first := value.Obj(value.Obj(rows[0]["envelope"])["intent"])
	second := value.Obj(value.Obj(rows[1]["envelope"])["intent"])
	if !value.Equal(value.Obj(value.Obj(first["after"])["mode.go"])["mode"], 0644) || !value.Equal(value.Obj(value.Obj(second["before"])["mode.go"])["mode"], 0600) {
		t.Fatal("next A effect lost original or cumulative sibling modes", first, second)
	}
	retained, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	paid := f.nativeCalls
	repeated, err := run(a, nil)
	if err != nil || !repeated.Complete || !repeated.Reused || !value.Equal(repeated.NativeEvidence, out.NativeEvidence) || f.calls != 2 || f.nativeCalls != paid {
		t.Fatal("continued original task replayed native work", repeated, err, f.calls)
	}
	current, err := f.store.Read()
	if err != nil || !value.Equal(current, retained) {
		t.Fatal("continued reuse changed identities/history/allowances", err)
	}
}

func TestImplementationSiblingFixtureRuntimeRemainsConsumed(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"bytes", "executable-mode", "resource", "missing"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			run := productionSiblingRunner(t, f)
			request := siblingRequest(f, "runtime-capture", "modify.go")
			first, err := run(request, nil)
			if err != nil || !first.Complete {
				t.Fatal(first.State, err)
			}
			spec, err := f.managed.Spec(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if value.Obj(value.Obj(spec["skill"])["resources"])["go_runtime"] != f.fixtureRuntime {
				t.Fatal("offline runtime was replaced by the test executable")
			}
			manifest, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			entry := value.Obj(value.Obj(manifest["entries"])[refreshKey(f, request)])
			runtime := value.Obj(value.Obj(value.Obj(entry["components"])["skill"])["resources"])["go_runtime"]
			want := value.Map{"kind": "file", "sha256": value.Hash([]byte("offline-implementation-runtime-v1\n")), "executable": false, "link": nil}
			if !value.Equal(runtime, want) {
				t.Fatal("claim omitted original runtime", runtime)
			}
			if err := f.sdk.validateEvidence(context.Background(), request.ID, first.NativeEvidence); err != nil {
				t.Fatal("worker evidence lost capture", err)
			}
			switch change {
			case "bytes":
				if err = os.Chmod(f.fixtureRuntime, 0644); err == nil {
					err = os.WriteFile(f.fixtureRuntime, []byte("changed-offline-runtime\n"), 0444)
				}
			case "executable-mode":
				err = os.Chmod(f.fixtureRuntime, 0544)
			case "resource":
				f.fixtureRuntime = filepath.Join(t.TempDir(), "different-runtime")
				err = os.WriteFile(f.fixtureRuntime, []byte("different-offline-runtime\n"), 0444)
			case "missing":
				err = os.Remove(f.fixtureRuntime)
			}
			if err != nil {
				t.Fatal(err)
			}
			calls, native := f.calls, f.nativeCalls
			out, err := run(request, nil)
			if err == nil || out.Complete || out.Reused || f.calls != calls || f.nativeCalls != native {
				t.Fatal("changed runtime reused or replayed work", change, out.State, err, f.calls, f.nativeCalls)
			}
			after, err := f.store.Read()
			if err != nil || !value.Equal(after, manifest) {
				t.Fatal("runtime rejection changed original history", err)
			}
		})
	}
}

func TestManagedImplementationContinuationRefreshesIndexBaseline(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	var session *implementationSession
	tools := f.sdk.ToolsContext
	f.sdk.ToolsContext = func(ctx context.Context, request Request) ([]agents.Tool, error) {
		session = request.implementation
		return tools(ctx, request)
	}
	f.effects = allImplementationEffects()[:2]
	f.beforeEffect = func(_ context.Context, _ agents.Request, _ agents.Tool, effect fileEffect) error {
		if effect.Path == "modify.go" {
			// Model a stale in-memory generation while retaining the exact
			// durable anchor and actual index for the continuation proof.
			if session == nil || session.baseline["projection_anchor"] == nil {
				return errors.New("missing first applied effect")
			}
			session.baseline["index"] = value.Map{"head": "stale"}
		}
		return nil
	}
	if out, err := f.execute(); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	index, err := sourceIndexEvidence(t.Context(), f.directory)
	if err != nil || !value.Equal(session.baseline["index"], index) {
		t.Fatal("continued effect retained stale index", err)
	}
}

func TestManagedImplementationSiblingBaselineSurvivesRejectedEdit(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	run := productionSiblingRunner(t, f)
	a, b := siblingRequest(f, "editor", "modify.go"), siblingRequest(f, "sibling", "mode.go")
	var session *implementationSession
	tools := f.sdk.ToolsContext
	f.sdk.ToolsContext = func(ctx context.Context, req Request) ([]agents.Tool, error) {
		if req.ID == a.ID && req.implementation != nil {
			session = req.implementation
		}
		return tools(ctx, req)
	}
	retried := false
	next := fileEffect{Kind: "modify", Path: "modify.go", Expected: value.Hash([]byte("after\n")), ExpectedMode: 0644, Content: "continued\n", Mode: 0644}
	f.beforeEffect = func(ctx context.Context, _ agents.Request, tool agents.Tool, effect fileEffect) error {
		if effect != next {
			return nil
		}
		out, err := run(b, []fileEffect{allImplementationEffects()[4]})
		if err != nil || !out.Complete {
			return errors.Join(err, errors.New("sibling incomplete"))
		}
		invalid := next
		invalid.Expected = value.Hash([]byte("stale"))
		raw, err := value.Canonical(invalid)
		if err != nil {
			return err
		}
		if _, err = tool.Execute(ctx, raw); err == nil || !strings.Contains(err.Error(), "planned source bytes/mode changed") {
			return errors.Join(err, errors.New("expected rejected precondition"))
		}
		snapshot, err := f.workspace.Snapshot(ctx)
		if err != nil {
			return err
		}
		if session == nil || !value.Equal(session.baseline["workspace"], snapshot) {
			return errors.New("workspace still precedes accepted sibling after rejected edit")
		}
		retried = true
		return nil
	}
	out, err := run(a, []fileEffect{allImplementationEffects()[1], next})
	if err != nil || !out.Complete || !retried {
		t.Fatal(out, err, retried)
	}
}
