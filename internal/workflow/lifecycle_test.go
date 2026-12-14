package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func lifecyclePlan(id string) Request {
	return Request{ID: id, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-fix", Required: true, Options: value.Map{
		"tasks":        []any{value.Map{"skill": "test:blocked", "role": "reviewer"}, value.Map{"skill": "test:descendant", "role": "verifier"}, value.Map{"skill": "test:independent", "role": "reviewer"}},
		"alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}, "finalizers": []any{}}}, Inputs: value.Map{"task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}}}
}
func TestLifecycleRestartKeepsCompletedSiblingAndScopedBlocking(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	if _, err := tasks.CreateWorkflow(ctx, loc, id, ""); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	counts := map[string]int{}
	worker := workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		mu.Lock()
		counts[r.ID]++
		mu.Unlock()
		if r.ID == id+"/0" && !tasks.Continued(ctx).Retry {
			return Outcome{}, errors.New("needs retry")
		}
		return Outcome{Complete: true, Report: value.Map{"complete": true, "original": r.ID}}, nil
	})
	// Each reopening builds a new engine, as a new plugin server does.
	run := func(c tasks.Continuation, allow bool) (Outcome, error) {
		w, err := tasks.OpenWorkflow(loc, id, "")
		if err != nil {
			t.Fatal(err)
		}
		e := Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r", Lifecycle: w, Worker: worker, ExecutionIdentity: "read-only", Freshness: func(context.Context, Request) (tasks.Capture, error) {
			return tasks.Capture{Fingerprint: "fixture-v1", Cacheable: true}, nil
		}}
		if allow {
			e.Worker = workerFunc(func(_ context.Context, r Request) (Outcome, error) {
				mu.Lock()
				counts[r.ID]++
				mu.Unlock()
				return Outcome{Complete: true, Report: value.Map{"complete": true, "original": r.ID}}, nil
			})
		}
		return e.Execute(tasks.WithContinuation(ctx, c), lifecyclePlan(id))
	}
	out, err := run(tasks.Continuation{}, false)
	if err == nil || out.Complete || counts[id+"/0"] != 1 || counts[id+"/1"] != 0 || counts[id+"/2"] != 1 {
		t.Fatal(out, err, counts)
	}
	w, _ := tasks.OpenWorkflow(loc, id, "")
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if out, err = run(tasks.Continuation{}, false); err == nil || counts[id+"/0"] != 1 || counts[id+"/2"] != 1 {
		t.Fatal(out, err, counts)
	}
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	out, err = run(tasks.Continuation{Retry: true}, true)
	if err != nil || !out.Complete || counts[id+"/0"] != 2 || counts[id+"/1"] != 1 || counts[id+"/2"] != 1 {
		t.Fatal(out, err, counts)
	}
}

func TestLifecycleCancellationPreventsWaitingTasksAndRetainsEffects(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	if _, err := tasks.CreateWorkflow(ctx, loc, id, ""); err != nil {
		t.Fatal(err)
	}
	w, _ := tasks.OpenWorkflow(loc, id, "")
	calls := 0
	e := Engine{Lifecycle: w, Config: config.Loader{Locations: loc}, Concurrency: 1, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		calls++
		if err := w.Transition(context.Background(), "canceled"); err != nil {
			t.Error(err)
		}
		cancel()
		return Outcome{Report: value.Map{"unresolved_effect": "native-receipt"}}, context.Canceled
	})}
	out, err := e.Execute(ctx, lifecyclePlan(id))
	if !errors.Is(err, context.Canceled) || calls != 1 || out.Complete {
		t.Fatal(out, err, calls)
	}
	control, err := storage.Read(filepath.Join(w.Root, "control.json"))
	if err != nil || control["state"] != "canceled" {
		t.Fatal(control, err)
	}
	rows := value.Obj(control["tasks"])
	if len(rows) != 1 {
		t.Fatal("new tasks launched after stop", rows)
	}
	if err = w.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.Worker = workerFunc(func(context.Context, Request) (Outcome, error) { calls++; return Outcome{Complete: true}, nil })
	if _, err = e.Execute(tasks.WithContinuation(context.Background(), tasks.Continuation{Recover: "fabricated"}), lifecyclePlan(id)); err == nil || calls != 2 { // independent new work may continue; uncertain task cannot replay
		t.Fatal(err, calls)
	}
}

func TestLifecycleInvalidGraphAndUnavailableControllerBeforeNative(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	calls := 0
	e := Engine{Config: config.Loader{Locations: loc}, Worker: workerFunc(func(context.Context, Request) (Outcome, error) { calls++; return Outcome{Complete: true}, nil })}
	request := lifecyclePlan(tasks.ID())
	value.Obj(request.Inputs["task_dependencies"])["2"] = []any{"99"}
	if _, err := e.Execute(context.Background(), request); err == nil || calls != 0 {
		t.Fatal(err, calls)
	}
	request = lifecyclePlan(tasks.ID())
	request.Invocation.Options["tasks"] = []any{value.Map{"skill": "test:first", "role": "reviewer"}, value.Map{"skill": "dk-workflows:dk-pr-publish"}}
	request.Inputs = nil
	if _, err := e.Execute(context.Background(), request); err == nil || calls != 0 {
		t.Fatal(err, calls)
	}
}

func TestLifecycleManagedContinuationPreservesOriginalsAndConsumedBudgets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	if _, err := tasks.CreateWorkflow(ctx, loc, id, ""); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(loc, "github.com/o/r", "https://github.com/o/r/pull/1", "")
	if err != nil {
		t.Fatal(err)
	}
	guidance := filepath.Join(t.TempDir(), "guidance")
	if err = storage.Atomic(guidance, []byte("bounded review")); err != nil {
		t.Fatal(err)
	}
	spec := func(_ context.Context, r Request) (value.Map, error) {
		return value.Map{"repository": store.Subject["repository"], "pr": store.Subject["pr"], "task": value.Map{"id": r.ID, "instructions": "Assess supplied code"}, "skill": value.Map{"identity": "test:review", "resources": value.Map{"guidance": guidance}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{"previous": r.Inputs["previous"]}, "cacheable": true, "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": true, "skill_version": "go-leaf-0.1.0", "passes": []any{}}}, nil
	}
	counts := map[string]int{}
	native := workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		counts[r.ID]++
		complete := r.ID != id+"/0" || counts[r.ID] > 1
		raw := []byte(`{"complete":true,"findings":[],"evidence":[]}`)
		var workErr error
		if !complete {
			raw = []byte(`{"complete":false,"findings":[],"evidence":[]}`)
			workErr = errors.New("fixture failure")
		}
		return recordManagedFixture(t, store, r, Outcome{ID: r.ID, Complete: complete, Evidence: r.ID, Original: raw, NativeReceipt: value.Map{"taskId": r.ID, "text": string(raw), "cost": value.Map{"status": "completed"}}, Report: value.Map{"complete": complete, "findings": []any{}, "evidence": []any{}}}), workErr
	})
	run := func(retry bool) (Outcome, error) {
		w, _ := tasks.OpenWorkflow(loc, id, "")
		managed := &ManagedWorker{Store: store, Worker: native, Spec: spec, Start: tasks.StartOptions{Run: id, Cycle: id, Retry: retry}}
		e := Engine{Config: config.Loader{Locations: loc}, Lifecycle: w, Worker: managed}
		return e.Execute(tasks.WithContinuation(ctx, tasks.Continuation{Retry: retry}), lifecyclePlan(id))
	}
	if out, err := run(false); err == nil || out.Complete {
		t.Fatal(out, err)
	}
	before, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	entries := value.Obj(before["entries"])
	originals := map[string]string{}
	for key, raw := range entries {
		saved, err := store.Saved(value.Obj(raw))
		if err != nil {
			t.Fatal(err)
		}
		originals[key] = value.String(saved["original"])
	}
	w, _ := tasks.OpenWorkflow(loc, id, "")
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = run(false); err == nil {
		t.Fatal("blocked work replayed")
	}
	unchanged, err := store.Read()
	if err != nil || !value.Equal(before, unchanged) {
		t.Fatal("inspection changed native attempts or budgets", err)
	}
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if out, err := run(true); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	after, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	state := value.Obj(value.Obj(after["runs"])[id])
	if len(value.List(state["cycles"])) != 1 || len(value.Obj(state["retries"])) != 1 {
		t.Fatal("budgets reset or charged to new descendants", state)
	}
	for key, original := range originals {
		old := value.Obj(entries[key])
		saved, err := store.Saved(old)
		if err != nil || saved["original"] != original {
			t.Fatal("immutable original replaced", key, err)
		}
	}
	if counts[id+"/0"] != 2 || counts[id+"/1"] != 1 || counts[id+"/2"] != 1 {
		t.Fatal("completed sibling repeated", counts)
	}
}
