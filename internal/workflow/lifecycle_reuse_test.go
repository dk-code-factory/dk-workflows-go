package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type lifecycleFixture struct {
	testing                        *testing.T
	loc                            storage.Locations
	directory, id, model, contract string
	runtime                        string
	store                          *tasks.Store
	control                        *tasks.Workflow
	definition                     LeafDefinition
	counts                         map[string]int
	finishBlocked, uncertain       bool
	firstFailure                   bool
	configure                      func(*Engine, *ManagedWorker)
	requestOverride                func(Request) Request
	before                         func(context.Context, Request) (Request, error)
}

func newLifecycleFixture(t *testing.T) *lifecycleFixture {
	t.Helper()
	ctx := context.Background()
	f := &lifecycleFixture{testing: t, loc: storage.Locations{Home: t.TempDir()}, directory: t.TempDir(), id: tasks.ID(), model: "explicit-model", contract: "fixture-runtime-tools-v1", counts: map[string]int{}}
	f.runtime = filepath.Join(t.TempDir(), "fixture-runtime")
	if err := storage.Atomic(f.runtime, []byte("in-memory-managed-fixture-runtime-v1\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(ctx, f.directory, "init"); err != nil {
		t.Fatal(err)
	}
	var err error
	f.store, err = tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", "")
	if err != nil {
		t.Fatal(err)
	}
	f.control, err = tasks.CreateWorkflow(context.Background(), f.loc, f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	f.definition = LeafDefinition{Store: f.store, Config: config.Loader{Locations: f.loc}, Directory: f.directory, ReadOnly: true, Execution: func(Request) (value.Map, error) {
		return value.Map{"provider": "codex", "model": f.model, "contract": f.contract}, nil
	}}
	return f
}
func (f *lifecycleFixture) spec(ctx context.Context, request Request) (value.Map, error) {
	return f.definition.spec(ctx, request, f.runtime)
}
func (f *lifecycleFixture) request() Request {
	r := lifecyclePlan(f.id)
	r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-code-simplify", "role": "reviewer"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}}
	r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}}
	return r
}
func (f *lifecycleFixture) run(c tasks.Continuation) (Outcome, error) {
	native := workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		f.counts[r.ID]++
		complete := r.ID != f.id+"/1" || f.finishBlocked
		if r.ID == f.id+"/0" && f.firstFailure {
			complete = false
		}
		if !complete && f.uncertain {
			return Outcome{ID: r.ID, Accepted: true, Report: value.Map{"complete": false}}, errors.New("uncertain fixture launch")
		}
		report := completionFixtureReport(value.Map{"complete": complete, "findings": []any{}, "evidence": []any{}})
		if b, err := os.ReadFile(filepath.Join(f.directory, "ignored", "input")); err == nil {
			report["observed"] = string(b)
		}
		raw, _ := value.Canonical(report)
		var err error
		if !complete {
			err = errors.New("blocked fixture")
		}
		return Outcome{ID: r.ID, Complete: complete, Report: report, Original: raw, Evidence: r.ID, NativeReceipt: value.Map{"taskId": r.ID, "text": string(raw), "cost": value.Map{"status": "completed"}}}, err
	})
	managed := &ManagedWorker{Worker: native, Store: f.store, Spec: f.spec, Start: tasks.StartOptions{Run: f.id, Cycle: f.id}}
	e := Engine{Config: config.Loader{Locations: f.loc}, Lifecycle: f.control, Worker: managed, BeforeLeaf: f.before}
	if f.configure != nil {
		f.configure(&e, managed)
	}
	managed.Worker = managedFixtureWorker(f.testing, f.store, managed.Worker)
	request := f.request()
	if f.requestOverride != nil {
		request = f.requestOverride(request)
	}
	return e.Execute(tasks.WithContinuation(context.Background(), c), request)
}
func (f *lifecycleFixture) resume(t *testing.T, c tasks.Continuation) (Outcome, error) {
	t.Helper()
	if err := f.control.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f.run(c)
}
func lifecycleTasks(t *testing.T, out Outcome) []Outcome {
	t.Helper()
	rows, ok := out.Report["tasks"].([]Outcome)
	if !ok {
		t.Fatal(out)
	}
	return rows
}

func TestLifecycleManagedReuseRetainsCacheabilityGuards(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ignored input", "implicit model", "missing reuse contract", "eligible continuation"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			switch mode {
			case "ignored input":
				if err := storage.Atomic(filepath.Join(f.directory, ".gitignore"), []byte("ignored/\n")); err != nil {
					t.Fatal(err)
				}
				if err := storage.Atomic(filepath.Join(f.directory, "ignored", "input"), []byte("original")); err != nil {
					t.Fatal(err)
				}
			case "implicit model":
				f.model = ""
			case "missing reuse contract":
				f.contract = ""
			}
			out, err := f.run(tasks.Continuation{})
			if err == nil || !lifecycleTasks(t, out)[0].Complete {
				t.Fatal(out, err)
			}
			if mode == "ignored input" {
				if err := storage.Atomic(filepath.Join(f.directory, "ignored", "input"), []byte("changed")); err != nil {
					t.Fatal(err)
				}
			}
			f.finishBlocked = true
			out, err = f.resume(t, tasks.Continuation{Retry: true})
			first := lifecycleTasks(t, out)[0]
			if mode == "eligible continuation" {
				if err != nil || !out.Complete || !first.Reused || f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 2 {
					t.Fatal(out, err, f.counts)
				}
			} else if err == nil || first.Complete || first.Reused || !strings.Contains(first.Error, "eligible for reuse") || f.counts[f.id+"/0"] != 1 {
				t.Fatal("unsafe checkpoint accepted", out, err, f.counts)
			}
		})
	}
}

func TestLifecycleManagedReuseValidatesOriginalArtifacts(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing original", "corrupt native envelope"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			if _, err := f.run(tasks.Continuation{}); err == nil {
				t.Fatal("expected blocked sibling")
			}
			manifest, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			path := ""
			for _, raw := range value.Obj(manifest["entries"]) {
				entry := value.Obj(raw)
				if value.Obj(value.Obj(entry["components"])["task"])["id"] == f.id+"/0" {
					path = filepath.Join(f.store.Root, "results", value.String(value.Obj(entry["result"])["file"]))
				}
			}
			if path == "" {
				t.Fatal("missing original fixture")
			}
			if mode == "missing original" {
				err = os.Remove(path)
			} else {
				err = storage.Atomic(path, []byte(`{"native_execution":{"evidence":"corrupted"}}`))
			}
			if err != nil {
				t.Fatal(err)
			}
			preparation := 0
			f.before = func(_ context.Context, r Request) (Request, error) {
				if r.ID == f.id+"/0" {
					preparation++
				}
				return r, nil
			}
			out, err := f.resume(t, tasks.Continuation{})
			first := lifecycleTasks(t, out)[0]
			if err == nil || first.Complete || first.Reused || preparation != 0 || f.counts[f.id+"/0"] != 1 {
				t.Fatal("damaged original masked by checkpoint", out, err, preparation, f.counts)
			}
		})
	}
}

func TestLifecycleCaptureFollowsPrerequisiteSelection(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	selected := "before-discovery"
	f.definition.Refresh = func(_ context.Context, r Request) (Request, error) {
		r.Inputs = value.Merge(r.Inputs, value.Map{"repository_decisions": value.Map{"selection_fingerprint": selected}})
		return r, nil
	}
	f.before = func(_ context.Context, r Request) (Request, error) {
		selected = "after-discovery"
		return f.definition.Refresh(context.Background(), r)
	}
	out, err := f.run(tasks.Continuation{})
	if err == nil || !lifecycleTasks(t, out)[0].Complete {
		t.Fatal(out, err)
	}
	out, err = f.resume(t, tasks.Continuation{})
	first := lifecycleTasks(t, out)[0]
	if err == nil || !first.Complete || !first.Reused || f.counts[f.id+"/0"] != 1 {
		t.Fatal("own prerequisites invalidated completed sibling", out, err, f.counts)
	}
}

func TestLifecycleRejectsInvalidContinuationBeforePreparation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"blocked without retry", "terminal arbitrary recovery", "uncertain arbitrary recovery", "valid recovery"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.uncertain = mode == "uncertain arbitrary recovery" || mode == "valid recovery"
			if _, err := f.run(tasks.Continuation{}); err == nil {
				t.Fatal("expected blocked sibling")
			}
			prepared := 0
			f.before = func(_ context.Context, r Request) (Request, error) {
				if r.ID == f.id+"/1" {
					prepared++
				}
				return r, nil
			}
			c := tasks.Continuation{}
			if mode != "blocked without retry" {
				c.Recover = "not-an-active-claim"
			}
			if mode == "valid recovery" {
				manifest, err := f.store.Read()
				if err != nil {
					t.Fatal(err)
				}
				for _, raw := range value.Obj(manifest["entries"]) {
					entry := value.Obj(raw)
					if value.Obj(value.Obj(entry["components"])["task"])["id"] == f.id+"/1" {
						c.Recover = value.String(value.Obj(entry["claim"])["id"])
					}
				}
				if c.Recover == "not-an-active-claim" {
					t.Fatal("missing native claim")
				}
				f.finishBlocked = true
				f.uncertain = false
			}
			out, err := f.resume(t, c)
			if mode == "valid recovery" {
				if err != nil || !out.Complete || prepared != 1 || f.counts[f.id+"/1"] != 2 {
					t.Fatal(out, err, prepared, f.counts)
				}
			} else if err == nil || prepared != 0 || f.counts[f.id+"/1"] != 1 {
				t.Fatal("invalid transition reached prerequisites", out, err, prepared, f.counts)
			}
		})
	}
}

func TestLifecycleSavedZeroRetryCeilingAndRecoveryOnlyLocalTask(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"saved zero", "recovery only"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			loc := storage.Locations{Home: t.TempDir()}
			loader := config.Loader{Locations: loc}
			scope, err := loader.ScopePath("")
			if err != nil {
				t.Fatal(err)
			}
			setLimit := func(n int) {
				t.Helper()
				if err := storage.Write(scope, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-pr-fix": value.Map{"options": value.Map{"limits": value.Map{"retries_per_task": n}}}}}); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "saved zero" {
				setLimit(0)
			}
			id := tasks.ID()
			control, _ := tasks.CreateWorkflow(context.Background(), loc, id, "")
			r := lifecyclePlan(id)
			r.Inputs = nil
			r.Invocation.Options["tasks"] = []any{value.Map{"skill": "test:blocked", "role": "reviewer"}}
			calls, preparations := 0, 0
			e := Engine{Config: loader, Lifecycle: control, Worker: workerFunc(func(context.Context, Request) (Outcome, error) {
				calls++
				return Outcome{}, errors.New("blocked fixture")
			}), BeforeLeaf: func(_ context.Context, r Request) (Request, error) { preparations++; return r, nil }}
			if _, err := e.Execute(ctx, r); err == nil {
				t.Fatal("expected failure")
			}
			continuation := tasks.Continuation{Retry: true}
			if mode == "recovery only" {
				continuation = tasks.Continuation{Recover: "arbitrary"}
			}
			for i := 0; i < 2; i++ {
				if i == 1 && mode == "saved zero" {
					setLimit(1)
				}
				if err := control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := e.Execute(tasks.WithContinuation(ctx, continuation), r); err == nil || calls != 1 || preparations != 1 {
					t.Fatal("retry admission weakened", err, calls, preparations)
				}
			}
		})
	}
}

func TestLifecycleNestedPreflightUsesExecutionTaskIDs(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	r := lifecyclePlan("root")
	r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}}}
	r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{value.Map{"skill": "test:nested"}}}}, value.Map{"skill": "test:following", "role": "verifier"}}
	ids := []string{}
	e := Engine{Config: config.Loader{Locations: loc}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		ids = append(ids, r.ID)
		return Outcome{Complete: true}, nil
	})}
	out, err := e.Execute(context.Background(), r)
	if err != nil || !out.Complete || !value.Equal(ids, []string{"root/0/0", "root/1"}) {
		t.Fatal(out, err, ids)
	}
}

func TestLifecycleScheduledHistoricalPhaseKeepsOriginal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLifecycleFixture(t)
	guidance := filepath.Join(f.directory, "guidance")
	if err := storage.Atomic(guidance, []byte("original source")); err != nil {
		t.Fatal(err)
	}
	phaseCalls := 0
	worker := workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		complete := r.ReviewerPhase == "start"
		if complete {
			phaseCalls++
		}
		report := completionFixtureReport(value.Map{"complete": complete, "findings": []any{}, "evidence": []any{}})
		raw, _ := value.Canonical(report)
		return Outcome{Complete: complete, Report: report, Original: raw, Evidence: r.ID, NativeReceipt: value.Map{"taskId": r.ID, "text": string(raw), "cost": value.Map{"status": "completed"}}}, nil
	})
	spec := func(_ context.Context, r Request) (value.Map, error) {
		return value.Map{"repository": f.store.Subject["repository"], "pr": f.store.Subject["pr"], "task": value.Map{"id": r.ID, "instructions": r.Invocation.Instructions}, "skill": value.Map{"identity": "test:phase", "resources": value.Map{"guidance": guidance}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": false, "go_reviewer_identity": value.MustDigest(r.Invocation), "native_review": value.Map{"schema": 2, "required": true, "skill_version": "go-leaf-0.1.0", "passes": []any{}}}, nil
	}
	managed := &ManagedWorker{Worker: worker, Store: f.store, Spec: spec, Start: tasks.StartOptions{Run: f.id, Cycle: f.id}}
	managed.Worker = managedFixtureWorker(t, f.store, managed.Worker)
	e := Engine{Config: config.Loader{Locations: f.loc}, Lifecycle: f.control, Worker: managed}
	r := Request{ID: f.id, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-reviewers-run", Options: value.Map{"reviewers": []any{value.Map{"instructions": "phase", "schedule": "start"}, value.Map{"instructions": "blocking body"}}}}}
	if out, err := e.Execute(ctx, r); err == nil || out.Complete || phaseCalls != 1 {
		t.Fatal(out, err, phaseCalls)
	}
	if err := storage.Atomic(guidance, []byte("updated source")); err != nil {
		t.Fatal(err)
	}
	if err := f.control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := e.Execute(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}), r)
	phases := lifecycleTasks(t, out)
	if err == nil || phaseCalls != 1 || len(phases) == 0 || !phases[0].Complete {
		t.Fatal("completed historical phase was invalidated by source progress", out, err, phaseCalls)
	}
}

func TestLifecycleTerminalGapRequiresManagedOriginals(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	if raw, err := f.control.Completed(context.Background()); err != nil || raw == nil {
		t.Fatal("missing terminal fixture", err)
	}
	if err := f.control.ValidateManagedOriginals(context.Background(), f.store); err != nil {
		t.Fatal(err)
	}
	original, err := tasks.NewImplementationStore(f.loc, "github.com/o/r", "", f.directory)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.control.ValidateManagedOriginals(context.Background(), original, f.store); err != nil {
		t.Fatal("linked PR originals not found after checking the repository", err)
	}
	manifest, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range value.Obj(manifest["entries"]) {
		entry := value.Obj(raw)
		if value.Obj(value.Obj(entry["components"])["task"])["id"] == f.id+"/0" {
			if err := os.Remove(filepath.Join(f.store.Root, "results", value.String(value.Obj(entry["result"])["file"]))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.control.ValidateManagedOriginals(context.Background(), f.store); err == nil {
		t.Fatal("terminal transport recovery accepted a missing original")
	}
	if f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 {
		t.Fatal("terminal validation replayed work", f.counts)
	}
}

func TestLifecycleResumesCanonicalAndLegacyTaskSelectors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	// Reconstruct a request admitted before relative aliases were removed.
	legacy := f.request()
	var err error
	legacy.Invocation, err = f.definition.Config.Configured(legacy.Invocation, "", "")
	if err != nil {
		t.Fatal(err)
	}
	value.Obj(legacy.Inputs["task_dependencies"])[f.id+"/1"] = []any{}
	identity := value.MustDigest(value.Map{"request": legacy, "execution": ""})
	if err = f.control.Admit(ctx, identity); err != nil {
		t.Fatal(err)
	}
	if out, err := f.resume(t, tasks.Continuation{}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	f.requestOverride = func(r Request) Request {
		r.Inputs["task_dependencies"] = value.Map{f.id + "/1": []any{}}
		return r
	}
	if out, err := f.resume(t, tasks.Continuation{}); err != nil || !out.Complete || f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 {
		t.Fatal(out, err, f.counts)
	}
}
