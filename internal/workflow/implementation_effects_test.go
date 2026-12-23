package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type implementationFixture struct {
	t              *testing.T
	loc            storage.Locations
	directory      string
	fixtureRuntime string
	workspace      *gitstate.Workspace
	store          *tasks.Store
	runtime        *Runtime
	managed        *ManagedWorker
	sdk            *SDKWorker
	request        Request
	calls          int
	nativeCalls    int
	effects        []fileEffect
	fault          func(string) error
	beforeEffect   func(context.Context, agents.Request, agents.Tool, fileEffect) error
}

func newImplementationFixture(t *testing.T) *implementationFixture {
	t.Helper()
	return newImplementationFixtureForPR(t, "")
}

func newImplementationFixtureForPR(t *testing.T, pr string) *implementationFixture {
	t.Helper()
	ctx := context.Background()
	source := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	for _, name := range []string{"modify.go", "delete.go", "rename.go", "mode.go"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte("before\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "."}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "-m", "Base"}} {
		if _, err := tasks.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	workspace, err := gitstate.PrepareWorkspace(ctx, loc, tasks.ID(), source, value.Hash([]byte("implementation fixture")))
	if err != nil {
		t.Fatal(err)
	}
	info, err := workspace.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"modify.go", "delete.go", "rename.go", "mode.go"} {
		if err := os.Chmod(filepath.Join(info.Directory, name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	var store *tasks.Store
	if pr == "" {
		store, err = tasks.NewRepository(loc, "github.com/o/r", info.Directory)
	} else {
		store, err = tasks.New(loc, "github.com/o/r", pr, info.Directory)
	}
	if err != nil {
		t.Fatal(err)
	}
	fixtureRuntime := filepath.Join(t.TempDir(), "implementation-runtime-v1")
	if err := os.WriteFile(fixtureRuntime, []byte("offline-implementation-runtime-v1\n"), 0444); err != nil {
		t.Fatal(err)
	}
	f := &implementationFixture{fixtureRuntime: fixtureRuntime, t: t, loc: loc, directory: info.Directory, workspace: workspace, store: store, request: Request{ID: "implementation-task", Role: "implementation", Invocation: config.Invocation{Instructions: "Implement the supplied exact changes", Required: true}, Inputs: value.Map{}}}
	f.runtime = &Runtime{Locations: loc, Directory: info.Directory, Repository: "github.com/o/r", Workspace: workspace, Effects: store}
	f.sdk = &SDKWorker{Directory: info.Directory, Model: "gpt-5", Config: config.Loader{Locations: loc}}
	f.sdk.ToolsContext = func(ctx context.Context, r Request) ([]agents.Tool, error) {
		if r.implementation != nil {
			r.implementation.fault = f.fault
		}
		return f.runtime.RepositoryToolsContext(ctx, r.Role == "implementation", r)
	}
	f.sdk.Backend = leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
		f.calls++
		for _, effect := range f.effects {
			var selected *agents.Tool
			for i := range r.Agent.Tools {
				if r.Agent.Tools[i].Name == "apply_file_effect" {
					selected = &r.Agent.Tools[i]
				}
			}
			if selected == nil {
				return agents.Response{}, errors.New("missing managed effect tool")
			}
			if f.beforeEffect != nil {
				if err := f.beforeEffect(ctx, r, *selected, effect); err != nil {
					return agents.Response{}, err
				}
			}
			raw, _ := json.Marshal(effect)
			result, err := selected.Execute(ctx, raw)
			if err != nil {
				return agents.Response{}, err
			}
			if value.Obj(result)["disposition"] != "applied" {
				return agents.Response{}, errors.New("effect lacks observed acceptance")
			}
		}
		return agents.Response{Text: completionFixtureJSON(`{"complete":true,"findings":[],"evidence":["observed source effects"],"summary":"implemented"}`)}, nil
	})
	definition := LeafDefinition{Store: store, Directory: info.Directory, Config: config.Loader{Locations: loc}, Execution: func(r Request) (value.Map, error) {
		return f.sdk.ExecutionIdentity(r, "implementation-offline-fixture-v1"), nil
	}}
	f.managed = &ManagedWorker{Store: store, Worker: f.sdk, Spec: func(ctx context.Context, r Request) (value.Map, error) {
		return definition.spec(ctx, r, fixtureRuntime)
	}, Start: tasks.StartOptions{Run: tasks.ID(), Cycle: tasks.ID()}}
	return f
}
func (f *implementationFixture) execute() (Outcome, error) {
	return f.executeContext(context.Background())
}
func (f *implementationFixture) executeContext(ctx context.Context) (Outcome, error) {
	e := Engine{Repository: f.runtime.Repository, Workspace: f.workspace, Config: config.Loader{Locations: f.loc}, Worker: f.managed, ReconcileEffects: f.runtime.ReconcileImplementationEffects}
	return e.Execute(ctx, f.request)
}
func allImplementationEffects() []fileEffect {
	hash := value.Hash([]byte("before\n"))
	return []fileEffect{{Kind: "add", Path: "new/created.go", Content: "created\n", Mode: 0644}, {Kind: "modify", Path: "modify.go", Expected: hash, ExpectedMode: 0644, Content: "after\n", Mode: 0644}, {Kind: "delete", Path: "delete.go", Expected: hash, ExpectedMode: 0644}, {Kind: "rename", Path: "renamed.go", PreviousPath: "rename.go", Expected: hash, ExpectedMode: 0644, Mode: 0644}, {Kind: "mode", Path: "mode.go", Expected: hash, ExpectedMode: 0644, Mode: 0600}}
}
func TestManagedImplementationSDKAllKindsAndImmutableReuse(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	f.effects = allImplementationEffects()
	out, err := f.execute()
	if err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	rows, err := f.store.SourceEdits("")
	if err != nil || len(rows) != 5 {
		t.Fatal(rows, err)
	}
	before, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	originals := map[string][]byte{}
	for _, entry := range value.Obj(before["entries"]) {
		saved, err := f.store.Saved(value.Obj(entry))
		if err != nil {
			t.Fatal(err)
		}
		originals[value.String(value.Obj(entry)["key"])], _ = value.Canonical(saved)
	}
	for _, row := range rows {
		intent := value.Obj(value.Obj(row["envelope"])["intent"])
		obs := value.Obj(row["observation"])
		if obs["disposition"] != "applied" || intent["directory"] != f.directory || value.Obj(intent["before"]) == nil || value.Obj(intent["after"]) == nil || !value.Text(value.Obj(row["envelope"])["fingerprint"]) {
			t.Fatal(row)
		}
	}
	// Fresh controller/managed instances must validate and reuse the same originals.
	reopened := *f.managed
	f.managed = &reopened
	out, err = f.execute()
	if err != nil || !out.Complete || !out.Reused || f.calls != 1 {
		t.Fatal(out, err, f.calls)
	}
	after, _ := f.store.Read()
	if !value.Equal(before, after) {
		t.Fatal("reuse changed retained identities or receipts")
	}
	info, err := f.workspace.Recover(context.Background())
	if err != nil || len(info.Owned) != 6 {
		t.Fatal(info, err)
	}
	for key, b := range originals {
		saved, err := f.store.Saved(value.Obj(value.Obj(after["entries"])[key]))
		now, _ := value.Canonical(saved)
		if err != nil || string(now) != string(b) {
			t.Fatal("immutable original changed", err)
		}
	}
}
func TestManagedImplementationPostEffectAuthorityContext(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"live freshness", "authority lost", "parent canceled"} {
		t.Run(tc, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixtureForPR(t, "https://github.com/o/r/pull/1")
			f.effects = []fileEffect{allImplementationEffects()[0]}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			denied := errors.New("current pull request no longer authorizes the edit")
			short := errors.New("live freshness inherited storage deadline")
			tools := f.sdk.ToolsContext
			checks := 0
			var postEffectErr error
			f.sdk.ToolsContext = func(ctx context.Context, request Request) ([]agents.Tool, error) {
				offered, err := tools(ctx, request)
				if err == nil && request.implementation != nil {
					request.implementation.authority = func(call context.Context, _ policies.Action) error {
						checks++
						if checks != 3 {
							return nil
						}
						rows, err := f.store.SourceEdits("")
						if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
							return errors.Join(err, errors.New("missing durable observation before post-effect check"))
						}
						switch tc {
						case "authority lost":
							return denied
						case "parent canceled":
							cancel()
							postEffectErr = call.Err()
							return postEffectErr
						default:
							deadline, ok := call.Deadline()
							if !ok || time.Until(deadline) <= recordGrace || time.Until(deadline) > livePRFreshnessTimeout {
								return short
							}
							return nil
						}
					}
				}
				return offered, err
			}
			out, err := f.executeContext(ctx)
			if checks != 3 {
				t.Fatalf("pre-effect and post-effect recheck count=%d: %v", checks, err)
			}
			switch tc {
			case "live freshness":
				if err != nil || !out.Complete {
					t.Fatalf("live post-effect freshness failed: %v", err)
				}
			case "authority lost":
				if !errors.Is(err, denied) || out.Complete {
					t.Fatalf("lost authority passed: %v", err)
				}
			case "parent canceled":
				if !errors.Is(postEffectErr, context.Canceled) || out.Complete {
					t.Fatalf("cancellation detached from live authority: %v / %v", postEffectErr, err)
				}
			}
			rows, readErr := f.store.SourceEdits("")
			data, fileErr := os.ReadFile(filepath.Join(f.directory, f.effects[0].Path))
			if readErr != nil || fileErr != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" || string(data) != f.effects[0].Content {
				t.Fatalf("exact applied source observation lost: %v / %v", readErr, fileErr)
			}
		})
	}
}

func TestManagedImplementationInterruptedEffectsReconcileWithoutReplay(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"before-intent", "after-intent", "after-parents", "during-rename", "after-application", "after-receipt"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			f.effects = []fileEffect{allImplementationEffects()[0]}
			if stage == "during-rename" {
				f.effects = []fileEffect{allImplementationEffects()[3]}
			}
			f.fault = func(point string) error {
				if point == stage {
					return errors.New("simulated process interruption")
				}
				return nil
			}
			out, err := f.execute()
			if err == nil || out.Complete {
				t.Fatal(out, err)
			}
			rows, err := f.store.SourceEdits("")
			if err != nil {
				t.Fatal(err)
			}
			if stage == "before-intent" {
				if len(rows) != 0 {
					t.Fatal(rows)
				}
				return
			}
			if len(rows) != 1 {
				t.Fatal(rows)
			}
			f.fault = nil
			err = f.runtime.ReconcileImplementationEffects(context.Background())
			partial := stage == "during-rename" || stage == "after-parents"
			if partial && (err == nil) {
				t.Fatal("partial state accepted")
			}
			if !partial && err != nil {
				t.Fatal(err)
			}
			rows, _ = f.store.SourceEdits("")
			want := "applied"
			if stage == "after-intent" {
				want = "not-applied"
			}
			if partial {
				want = "uncertain"
			}
			if value.Obj(rows[0]["observation"])["disposition"] != want {
				t.Fatal(rows, want)
			}
			before, _ := f.store.Read()
			_ = f.runtime.ReconcileImplementationEffects(context.Background())
			after, _ := f.store.Read()
			if !value.Equal(before, after) || f.calls != 1 {
				t.Fatal("recovery replayed or changed observations", f.calls)
			}
			if stage == "during-rename" {
				a, _ := os.ReadFile(filepath.Join(f.directory, "rename.go"))
				b, _ := os.ReadFile(filepath.Join(f.directory, "renamed.go"))
				if string(a) != "before\n" || string(b) != "before\n" {
					t.Fatal("partial rename lost an endpoint")
				}
			}
		})
	}
}
func TestManagedImplementationForeignBytesModesIndexAndReceiptDamage(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"bytes", "mode", "untracked", "index", "receipt"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			f.effects = []fileEffect{allImplementationEffects()[1]}
			if out, err := f.execute(); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			switch damage {
			case "bytes":
				_ = os.WriteFile(filepath.Join(f.directory, "modify.go"), []byte("foreign\n"), 0644)
			case "mode":
				_ = os.Chmod(filepath.Join(f.directory, "modify.go"), 0600)
			case "untracked":
				_ = os.WriteFile(filepath.Join(f.directory, "foreign.go"), []byte("foreign\n"), 0644)
			case "index":
				_, _ = tasks.Git(context.Background(), f.directory, "add", "modify.go")
			case "receipt":
				rows, _ := f.store.SourceEdits("")
				obs := value.Obj(rows[0]["observation"])
				b, _ := value.Canonical(obs)
				hash := value.Hash(b)
				_ = os.WriteFile(filepath.Join(f.store.Root, "results", "source-"+hash+".json"), []byte("{}"), 0600)
			}
			if out, err := f.execute(); err == nil || out.Complete || f.calls != 1 {
				t.Fatal("foreign state reused", out, err, f.calls)
			}
		})
	}
}
func TestManagedImplementationReadonlyAndUnknownCapabilityDenied(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	if _, err := applyImplementationEffect(context.Background(), f.directory, Request{Role: "reviewer"}, allImplementationEffects()[0]); err == nil {
		t.Fatal("read-only worker edited")
	}
	if _, err := f.runtime.RepositoryToolsContext(context.Background(), true, Request{Role: "reviewer"}); err == nil {
		t.Fatal("reviewer obtained alternate writes")
	}
	if _, err := f.runtime.RepositoryToolsContext(context.Background(), true, Request{Role: "implementation"}); err == nil {
		t.Fatal("fresh delivery bypassed task capability")
	}
	entries, _ := os.ReadDir(f.directory)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "new") {
			t.Fatal("denied effect created parents")
		}
	}
}

func TestDevelopmentControllerManagedImplementationChildAllKindsAndRestart(t *testing.T) {
	t.Parallel()
	testDevelopmentControllerManagedImplementationChildAllKindsAndRestart(t)
}

func testDevelopmentControllerManagedImplementationChildAllKindsAndRestart(t *testing.T) {
	t.Helper()
	f := newIssueAlternativeFixture(t)
	f.implement = true
	f.bound = true
	// Files in Git's checkout use the process umask; exact modes come from those
	// admitted filesystem bytes rather than an assumed Git executable mode.
	for _, name := range []string{"modify.go", "delete.go", "rename.go", "mode.go"} {
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte("before\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tasks.Git(context.Background(), f.dir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(context.Background(), f.dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Sources"); err != nil {
		t.Fatal(err)
	}
	tip, err := tasks.Git(context.Background(), f.dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	f.tip = strings.TrimSpace(string(tip))
	f.policy = implementationUnrelatedPolicy()
	effects := allImplementationEffects()
	// Admission uses the same source bytes but Git checkout applies current umask.
	mask := os.FileMode(0)
	probe := filepath.Join(t.TempDir(), "mode-probe")
	if err := os.WriteFile(probe, []byte("probe"), 0666); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(probe)
	mask = info.Mode().Perm()
	for i := range effects {
		if effects[i].Kind != "add" {
			effects[i].ExpectedMode = uint32(mask)
		}
	}
	if effects[4].Mode == effects[4].ExpectedMode {
		effects[4].Mode = 0640
	}
	f.implementationEffects = effects
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(status, err)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	if status["state"] != "blocked" || report["prerequisite"] != "draft" || f.calls[f.id+"/implementation"] != 1 {
		t.Fatal(status, f.calls)
	}
	plan, disposition, e := f.last.Workspace.ReconcileCommits(context.Background())
	if e != nil || disposition != "applied" || len(plan.Paths) != 6 {
		t.Fatal("all accepted kinds must enter real prepared commit", plan, disposition, e)
	}
	for path, wanted := range map[string]string{"modify.go": "after\n", "renamed.go": "before\n", "new/created.go": "created\n", "mode.go": "before\n"} {
		data, e := tasks.Git(context.Background(), f.last.Directory, "show", plan.After.Head+":"+path)
		if e != nil || string(data) != wanted {
			t.Fatal("prepared Git blob differs", path, string(data), e)
		}
	}
	for _, path := range []string{"delete.go", "rename.go"} {
		if _, e := tasks.Git(context.Background(), f.last.Directory, "cat-file", "-e", plan.After.Head+":"+path); e == nil {
			t.Fatal("owned deletion/rename source retained in commit", path)
		}
	}
	modeInfo, e := os.Stat(filepath.Join(f.last.Directory, "mode.go"))
	if e != nil || uint32(modeInfo.Mode().Perm()) != effects[4].Mode {
		t.Fatal("physical full ordinary mode lost", modeInfo, e)
	}
	before, err := f.last.Effects.Read()
	if err != nil {
		t.Fatal(err)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil {
		t.Fatal(status, err)
	}
	report = value.Obj(value.Obj(status["result"])["report"])
	if report["prerequisite"] != "draft" || f.calls[f.id+"/implementation"] != 1 || f.calls[f.id+"/issue-alternatives/assessment"] != 1 {
		t.Fatal(status, f.calls)
	}
	after, _ := f.last.Effects.Read()
	if !value.Equal(before, after) {
		t.Fatal("development restart changed original task/effect evidence")
	}
}

func implementationUnrelatedPolicy() *policies.Policy {
	return &policies.Policy{ID: "implementation", Source: policies.Source{Kind: "request", Quote: "Ask before implementation changes."}, Instruction: "Ask before implementation changes.", Scope: policies.Scope{Paths: []decisions.Selector{{Kind: "file", Path: "unrelated.go"}}}, Interpretation: "structured"}
}

func TestManagedImplementationExactPathGatesAllKinds(t *testing.T) {
	t.Parallel()
	for _, effect := range allImplementationEffects() {
		effect := effect
		t.Run(effect.Kind, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			f.effects = []fileEffect{effect}
			path := effect.Path
			if effect.Kind == "rename" {
				path = effect.PreviousPath
			}
			profile := policyFixture(t, f.loc, "github.com/o/r", path, false)
			control := repairControl(t, f.loc, tasks.ID(), profile)
			if err := control.Admit(context.Background(), "managed-gate-fixture"); err != nil {
				t.Fatal(err)
			}
			f.runtime.Engine = &Engine{Config: f.sdk.Config, Lifecycle: control, PolicyDirectory: f.directory, Repository: "github.com/o/r"}
			f.request.DecisionPolicies = profile
			f.request.Inputs = value.Map{"worker_safe": true, "correct": true}
			f.beforeEffect = func(ctx context.Context, native agents.Request, tool agents.Tool, e fileEffect) error {
				raw, _ := json.Marshal(e)
				if _, err := tool.Execute(ctx, raw); err == nil {
					return errors.New("matching gate was waived by worker labels")
				}
				rows, err := f.store.SourceEdits("")
				if err != nil || len(rows) != 0 {
					return errors.New("gate ran after durable effect admission")
				}
				if e.Kind == "add" {
					if _, err = os.Stat(filepath.Join(f.directory, "new")); !errors.Is(err, os.ErrNotExist) {
						return errors.New("gate created unchecked parents")
					}
				}
				// The legacy alternate tool is still the same managed broker and cannot
				// bypass an exact gate with a safe/correct label or unjournaled write.
				if e.Kind == "modify" {
					for _, alternate := range native.Agent.Tools {
						if alternate.Name == "write_file" {
							b, _ := json.Marshal(value.Map{"path": e.Path, "content": e.Content, "expected_sha256": e.Expected, "expected_mode": e.ExpectedMode})
							if _, err = alternate.Execute(ctx, b); err == nil {
								return errors.New("alternate tool bypassed managed gate")
							}
						}
					}
				}
				state, err := policies.Read(ctx, control)
				if err != nil {
					return err
				}
				count := 0
				for _, q := range state.Questions {
					if q.Purpose != "action" || q.Answer != nil {
						continue
					}
					if err = policies.AnswerQuestion(ctx, control, f.runtime.policyResolver(), policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "I permit this exact source effect", Interpretation: "permit this exact source effect", Permit: true}); err != nil {
						return err
					}
					count++
				}
				if count != 1 {
					return errors.New("exact gate did not retain one sourced action question")
				}
				return nil
			}
			if out, err := f.execute(); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			rows, _ := f.store.SourceEdits("")
			if len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
				t.Fatal(rows)
			}
		})
	}
}
func TestManagedImplementationSemanticGateUnknownDenies(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	f.effects = []fileEffect{allImplementationEffects()[1]}
	profile := policyFixture(t, f.loc, "github.com/o/r", "unrelated.go", false)
	profile.Bindings[0].Policy.Scope.Paths = nil
	profile.Bindings[0].Policy.Scope.Semantic = "changes authentication behavior"
	control := repairControl(t, f.loc, tasks.ID(), profile)
	if err := control.Admit(context.Background(), "managed-semantic-fixture"); err != nil {
		t.Fatal(err)
	}
	f.runtime.Engine = &Engine{Config: f.sdk.Config, Lifecycle: control, PolicyDirectory: f.directory, Repository: "github.com/o/r"}
	f.request.DecisionPolicies = profile
	f.request.Inputs = value.Map{"safe": true, "semantic_applicability": "not_applicable"}
	out, err := f.execute()
	if err == nil || out.Complete {
		t.Fatal("worker self-assessment granted permission", out, err)
	}
	rows, err := f.store.SourceEdits("")
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	got, _ := os.ReadFile(filepath.Join(f.directory, "modify.go"))
	if string(got) != "before\n" {
		t.Fatal("unknown semantics edited")
	}
}

func TestManagedImplementationSemanticNativeAssessmentEnablesExactEffect(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	effect := allImplementationEffects()[1]
	f.effects = []fileEffect{effect}
	profile := policyFixture(t, f.loc, "github.com/o/r", "unrelated.go", false)
	profile.Bindings[0].Policy.Scope.Paths = nil
	profile.Bindings[0].Policy.Scope.Semantic = "changes authentication behavior"
	control := repairControl(t, f.loc, tasks.ID(), profile)
	if err := control.Admit(context.Background(), "managed-semantic-native-fixture"); err != nil {
		t.Fatal(err)
	}
	f.runtime.Engine = &Engine{Config: f.sdk.Config, Lifecycle: control, PolicyDirectory: f.directory, Repository: "github.com/o/r"}
	f.request.DecisionPolicies = profile
	nativeCalls := 0
	assessmentWorker(f.runtime, func(Request, value.Map) error { nativeCalls++; return nil }, false)
	f.beforeEffect = func(ctx context.Context, _ agents.Request, tool agents.Tool, e fileEffect) error {
		raw, _ := json.Marshal(e)
		if _, err := tool.Execute(ctx, raw); err == nil {
			return errors.New("missing semantic evidence permitted effect")
		}
		changes, err := editChanges(e)
		if err != nil {
			return err
		}
		resolved, err := resolveDeclaredEffects(ctx, f.directory, f.request, changes)
		if err != nil {
			return err
		}
		tree, err := sourceEffectTree(ctx, f.directory)
		if err != nil {
			return err
		}
		index, err := sourceIndexEvidence(ctx, f.directory)
		if err != nil {
			return err
		}
		action := policies.Action{Boundary: "apply", Changes: resolved.Gated, Evidence: value.MustDigest(value.Map{"routes": resolved.Routes, "before": tree.Resources, "index": index})}
		a, err := f.runtime.AssessDecisionAction(ctx, f.request, action, map[string]string{e.Path: e.Content}, "user-gate", false)
		if err != nil {
			return err
		}
		if a == nil || a.Applicability != "not_applicable" {
			return errors.New("independent assessment did not resolve semantics")
		}
		return nil
	}
	if out, err := f.execute(); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	if nativeCalls != 1 || f.calls != 1 {
		t.Fatal("semantic work not independently attributed", nativeCalls, f.calls)
	}
}

func TestManagedImplementationConcurrentEndpointsPreserved(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"bytes", "mode", "rename-target", "parent-alias", "ignored", "history"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			effect := allImplementationEffects()[1]
			if change == "rename-target" {
				effect = allImplementationEffects()[3]
			}
			if change == "parent-alias" {
				effect = allImplementationEffects()[0]
			}
			f.effects = []fileEffect{effect}
			mutated := false
			f.fault = func(point string) error {
				if point != "after-intent" || mutated {
					return nil
				}
				mutated = true
				switch change {
				case "bytes":
					return os.WriteFile(filepath.Join(f.directory, "modify.go"), []byte("foreign bytes\n"), 0644)
				case "mode":
					return os.Chmod(filepath.Join(f.directory, "modify.go"), 0600)
				case "rename-target":
					return os.WriteFile(filepath.Join(f.directory, "renamed.go"), []byte("foreign target\n"), 0644)
				case "parent-alias":
					return os.Symlink(t.TempDir(), filepath.Join(f.directory, "new"))
				case "ignored":
					if err := os.WriteFile(filepath.Join(f.directory, ".gitignore"), []byte("foreign.secret\n"), 0644); err != nil {
						return err
					}
					return os.WriteFile(filepath.Join(f.directory, "foreign.secret"), []byte("foreign ignored\n"), 0600)
				case "history":
					_, err := tasks.Git(context.Background(), f.directory, "-c", "user.name=Foreign", "-c", "user.email=foreign@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "Foreign history")
					return err
				}
				return nil
			}
			if out, err := f.execute(); err == nil || out.Complete || !mutated {
				t.Fatal(out, err, mutated)
			}
			rows, err := f.store.SourceEdits("")
			if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "uncertain" {
				t.Fatal(rows, err)
			}
			f.fault = nil
			if err = f.runtime.ReconcileImplementationEffects(context.Background()); err == nil {
				t.Fatal("foreign state became replay permission")
			}
			if change == "bytes" {
				b, _ := os.ReadFile(filepath.Join(f.directory, "modify.go"))
				if string(b) != "foreign bytes\n" {
					t.Fatal("foreign bytes overwritten")
				}
			}
			if change == "rename-target" {
				a, _ := os.ReadFile(filepath.Join(f.directory, "rename.go"))
				b, _ := os.ReadFile(filepath.Join(f.directory, "renamed.go"))
				if string(a) != "before\n" || string(b) != "foreign target\n" {
					t.Fatal("rename endpoint overwritten")
				}
			}
		})
	}
}

func TestManagedImplementationWholeStopAfterIntentRetainsNotApplied(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	f.effects = []fileEffect{allImplementationEffects()[0]}
	control, err := tasks.CreateWorkflow(context.Background(), f.loc, tasks.ID(), f.directory)
	if err != nil {
		t.Fatal(err)
	}
	if err = control.Admit(context.Background(), "stop-fixture"); err != nil {
		t.Fatal(err)
	}
	f.runtime.Engine = &Engine{Config: f.sdk.Config, Repository: f.runtime.Repository, Lifecycle: control}
	f.fault = func(point string) error {
		if point == "after-intent" {
			return control.Transition(context.Background(), "canceled")
		}
		return nil
	}
	out, err := f.execute()
	if err == nil || out.Complete || f.calls != 1 {
		t.Fatal(out, err, f.calls)
	}
	rows, err := f.store.SourceEdits("")
	if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "not-applied" {
		t.Fatal(rows, err)
	}
	if _, err = os.Stat(filepath.Join(f.directory, "new")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("whole stop created parents")
	}
}

func TestManagedImplementationExactSourceScopeAndUnknownIDs(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	f.effects = []fileEffect{allImplementationEffects()[3]}
	paths := []string{"renamed.go"}
	f.request.Binding = &StageBinding{Paths: &paths}
	if out, err := f.execute(); err == nil || out.Complete || f.calls != 1 {
		t.Fatal("rename bypassed original endpoint scope", out, err, f.calls)
	}
	before, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.ObserveSourceEdit(context.Background(), "unknown", tasks.ID(), value.Map{"disposition": "applied"}); err == nil {
		t.Fatal("unknown edit receipt manufactured admission")
	}
	after, _ := f.store.Read()
	if !value.Equal(before, after) {
		t.Fatal("unknown edit changed native history")
	}
}

func TestDevelopmentPluginStartupReconcilesLostImplementationReceipt(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.implement = true
	f.policy = implementationUnrelatedPolicy()
	f.implementationEffects = []fileEffect{allImplementationEffects()[0]}
	f.implementationFault = func(point string) error {
		if point == "after-application" {
			return errors.New("lost effect receipt")
		}
		return nil
	}
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(status, err)
	}
	rows, err := f.last.Effects.SourceEdits("")
	if err != nil || len(rows) != 1 || rows[0]["observation"] != nil {
		t.Fatal(status, rows, err)
	}
	original, _ := f.last.Effects.Read()
	var claim string
	for _, raw := range value.Obj(original["entries"]) {
		entry := value.Obj(raw)
		if len(value.List(entry["go_source_edits"])) > 0 {
			claim = value.String(value.Obj(entry["claim"])["id"])
		}
	}
	if claim == "" {
		t.Fatal("lost receipt discarded native claim")
	}
	f.implementationFault = nil
	f.implementationEffects = nil
	status, err = f.run(&tasks.Continuation{Recover: claim})
	if err != nil {
		t.Fatal(status, err)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	if report["prerequisite"] != "draft" || f.calls[f.id+"/implementation"] != 2 {
		t.Fatal(status, f.calls)
	}
	rows, err = f.last.Effects.SourceEdits("")
	if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
		t.Fatal(rows, err)
	}
	current, _ := f.last.Effects.Read()
	for key, raw := range value.Obj(original["entries"]) {
		entry := value.Obj(raw)
		next := value.Obj(value.Obj(current["entries"])[key])
		oldAttempts := value.List(entry["attempts"])
		if len(value.List(entry["go_source_edits"])) == 0 {
			if !value.Equal(entry, next) {
				t.Fatal("recovery erased completed alternatives sibling")
			}
			continue
		}
		attempts := value.List(next["attempts"])
		if len(oldAttempts) != 1 || len(attempts) != 2 || value.Obj(attempts[0])["id"] != claim {
			t.Fatal("recovery reset task/allowance history", next)
		}
	}
	b, _ := os.ReadFile(filepath.Join(f.last.Directory, "new/created.go"))
	if string(b) != "created\n" {
		t.Fatal("accepted source missing")
	}
}

func TestDevelopmentOriginlessImplementationRetainsOriginalSourceIdentity(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.implement = true
	f.originless = true
	f.policy = implementationUnrelatedPolicy()
	f.implementationEffects = []fileEffect{allImplementationEffects()[0]}
	if _, err := tasks.Git(context.Background(), f.dir, "remote", "remove", "origin"); err != nil {
		t.Fatal(err)
	}
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(status, err)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	if report["prerequisite"] != "draft" {
		t.Fatal(status)
	}
	original := value.Clone(status["development"])
	if !strings.HasPrefix(value.String(value.Obj(original)["repository"]), "path:") || !strings.HasPrefix(value.String(f.last.Effects.Subject["repository"]), "local.invalid/development/") {
		t.Fatal(original, f.last.Effects.Subject)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil || f.calls[f.id+"/implementation"] != 1 || !value.Equal(original, status["development"]) {
		t.Fatal(status, err, f.calls)
	}
}

func TestManagedImplementationScopedNewFilesRemainReadableAndEditable(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	paths := []string{"new"}
	f.request.Binding = &StageBinding{Paths: &paths}
	add := allImplementationEffects()[0]
	modify := fileEffect{Kind: "modify", Path: add.Path, Expected: value.Hash([]byte(add.Content)), ExpectedMode: 0644, Mode: 0644, Content: "revised\n"}
	f.effects = []fileEffect{add, modify}
	f.beforeEffect = func(ctx context.Context, native agents.Request, _ agents.Tool, e fileEffect) error {
		if e.Kind != "modify" {
			return nil
		}
		for _, tool := range native.Agent.Tools {
			if tool.Name == "read_file" {
				raw, _ := json.Marshal(value.Map{"path": add.Path})
				result, err := tool.Execute(ctx, raw)
				if err != nil {
					return err
				}
				if value.Obj(result)["sha256"] != modify.Expected {
					return errors.New("new owned file not readable with exact current bytes")
				}
			}
			if tool.Name == "list_files" {
				result, err := tool.Execute(ctx, json.RawMessage(`{"path":"new"}`))
				if err != nil {
					return err
				}
				if len(value.List(value.Obj(result)["files"])) != 1 {
					return errors.New("new owned file missing from scoped listing")
				}
			}
		}
		return nil
	}
	if out, err := f.execute(); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
}
