package workflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestInjectedSimplifierResolvesSavedDefaultsBeforeExecution(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"reviewer", "implementation"} {
		calls := 0
		e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
			calls++
			if !strings.HasPrefix(r.Invocation.Instructions, "Governing simplification contract: priority=change-first.") || !strings.HasSuffix(r.Invocation.Instructions, "\n\nAdditional configured instructions:\nSaved simplification guidance") || r.Invocation.Agent["model"] != "saved-model" || config.ReasoningEffort(r.Invocation.Agent) != "high" || r.Invocation.Required {
				t.Fatal("injected reviewer lost its saved defaults", r)
			}
			return Outcome{Complete: false}, nil // optional saved reviewer does not block the plan
		}))
		path, err := e.Config.ScopePath("")
		if err != nil {
			t.Fatal(err)
		}
		if err := storage.Write(path, value.Map{"skill_defaults": value.Map{"test:simplify": value.Map{
			"role": role, "required": false, "instructions": "Saved simplification guidance", "agent": value.Map{"model": "saved-model", "reasoning_effort": "high"},
		}}}); err != nil {
			t.Fatal(err)
		}
		request := scheduledRequest()
		request.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{}}}}
		request.Invocation.Options["finalizers"] = []any{}
		request.Invocation.Options["simplification"] = value.Map{"enabled": true, "reviewer": value.Map{"skill": "test:simplify", "required": false}}
		out, err := e.Execute(context.Background(), request)
		if role == "reviewer" && (err != nil || !out.Complete || calls != 1) {
			t.Fatal(out, err, calls)
		}
		if role == "implementation" && (err == nil || calls != 0) {
			t.Fatal("saved invalid role escaped preflight", err, calls)
		}
	}
}

func TestDependencyProjectionHandlesNestedAggregates(t *testing.T) {
	t.Parallel()
	leaf := Outcome{ID: "review", Complete: true, Report: value.Map{"summary": "stable"}, Evidence: "original"}
	first := aggregate("nested", []Outcome{aggregate("reviewers", []Outcome{leaf})})
	leaf.Reused = true
	resumed := aggregate("nested", []Outcome{aggregate("reviewers", []Outcome{leaf})})
	if !value.Equal(dependencyOutcomes([]Outcome{first}), dependencyOutcomes([]Outcome{resumed})) {
		t.Fatal("execution reuse changed dependency identity")
	}
	if !value.Equal(resumed.Report, aggregate("nested", []Outcome{aggregate("reviewers", []Outcome{leaf})}).Report) {
		t.Fatal("projection mutated the original outcomes")
	}
}

func TestManagedPlanResumeKeepsReviewAndFinalizerFingerprints(t *testing.T) {
	t.Parallel()
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprint(interrupted), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, err := tasks.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "https://github.com/o/r/pull/1", "")
			if err != nil {
				t.Fatal(err)
			}
			resource := filepath.Join(t.TempDir(), "guidance")
			if err := storage.Atomic(resource, []byte("stable fixture guidance")); err != nil {
				t.Fatal(err)
			}
			calls, stop := 0, interrupted
			var managed *ManagedWorker
			worker := workerFunc(func(_ context.Context, r Request) (Outcome, error) {
				calls++
				if r.Invocation.Skill == "test:after" && stop {
					stop = false
					return Outcome{Accepted: true}, errors.New("interrupted native response")
				}
				original := []byte(`{"complete":true,"findings":[],"evidence":[]}`)
				id := fmt.Sprintf("fixture-%d", calls)
				return recordManagedFixture(t, store, r, Outcome{Complete: true, Original: original, Report: value.Map{"complete": true, "findings": []any{}, "evidence": []any{}}, Evidence: id,
					NativeReceipt: value.Map{"taskId": id, "text": string(original), "cost": value.Map{"status": "completed"}}}), nil
			})
			managed = &ManagedWorker{Store: store, Worker: worker, Start: tasks.StartOptions{Run: "run", Cycle: "cycle-1"}, Spec: func(_ context.Context, r Request) (value.Map, error) {
				return value.Map{"repository": store.Subject["repository"], "pr": store.Subject["pr"], "task": value.Map{"id": r.ID, "instructions": "Fixture assignment"},
					"skill": value.Map{"identity": "test:fixture", "resources": value.Map{"guidance": resource}}, "instructions": value.Map{}, "inputs": value.Map{},
					"options": value.Map{"dependencies": r.Inputs}, "cacheable": true, "governing_inputs_complete": true,
					"native_review": value.Map{"schema": 2, "required": true, "skill_version": "fixture-v1", "passes": []any{}}}, nil
			}}
			e := reviewerEngine(t, managed)
			request := scheduledRequest()
			request.Invocation.Options["tasks"] = []any{
				value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{value.Map{"instructions": "Review correctness"}}}},
				value.Map{"skill": "test:after", "role": "verifier"},
			}
			request.Invocation.Options["finalizers"] = []any{value.Map{"skill": "test:final", "role": "verifier"}}
			out, err := e.Execute(ctx, request)
			if interrupted {
				if err == nil || calls != 2 {
					t.Fatal(out, err, calls)
				}
				manifest, err := store.Read()
				if err != nil {
					t.Fatal(err)
				}
				for _, raw := range value.Obj(manifest["entries"]) {
					if claim := value.Obj(value.Obj(raw)["claim"]); claim != nil {
						managed.Start.Recover = value.String(claim["id"])
					}
				}
				if managed.Start.Recover == "" {
					t.Fatal("interruption lost active claim")
				}
			} else if err != nil || !out.Complete || calls != 3 {
				t.Fatal(out, err, calls)
			}
			managed.Store = &tasks.Store{Root: store.Root, Subject: store.Subject}
			out, err = e.Execute(ctx, request)
			want := 3
			if interrupted {
				want = 4
			}
			if err != nil || !out.Complete || calls != want {
				t.Fatal("fresh-session resume changed dependent fingerprints", out, err, calls)
			}
			if interrupted && managed.Start.Recover == "" {
				t.Fatal("mutated caller recovery options")
			}
			managed.Store = &tasks.Store{Root: store.Root, Subject: store.Subject}
			if out, err = e.Execute(ctx, request); err != nil || !out.Complete || calls != want {
				t.Fatal("finalizer was not reusable", out, err, calls)
			}
			request.Inputs = value.Map{"governing_context": "changed"}
			if _, err := e.Execute(ctx, request); err == nil || calls != want {
				t.Fatal("changed inputs escaped cycle invalidation", err, calls)
			}
		})
	}
}

func TestDependencyProjectionPreservesCustomLeafTaskData(t *testing.T) {
	t.Parallel()
	for _, inputKey := range []string{"previous", "tasks"} {
		t.Run(inputKey, func(t *testing.T) {
			t.Parallel()
			calls := 0
			report := value.Map{"complete": true, "findings": []any{}, "tasks": []any{value.Map{"id": "analysis", "reused": true}}}
			e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
				calls++
				if r.Invocation.Skill == "test:producer" {
					return Outcome{Complete: true, Report: report}, nil
				}
				predecessor := value.Obj(value.List(r.Inputs[inputKey])[0])
				received := value.Obj(predecessor["report"])
				if !value.Equal(received, report) {
					t.Errorf("semantic leaf data changed: got %v, want %v", received, report)
				}
				return Outcome{Complete: true}, nil
			}))
			request := scheduledRequest()
			producer := value.Map{"skill": "test:producer", "role": "reviewer"}
			consumer := value.Map{"skill": "test:consumer", "role": "verifier"}
			request.Invocation.Options["tasks"] = []any{producer}
			request.Invocation.Options["finalizers"] = []any{}
			if inputKey == "previous" {
				request.Invocation.Options["tasks"] = []any{producer, consumer}
			} else {
				request.Invocation.Options["finalizers"] = []any{consumer}
			}
			if out, err := e.Execute(context.Background(), request); err != nil || !out.Complete || calls != 2 {
				t.Fatal(out, err, calls)
			}
		})
	}
}

func TestManagedRecoveryKeepsFailureAndCancellationEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := tasks.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "https://github.com/o/r/pull/1", "")
	if err != nil {
		t.Fatal(err)
	}
	resource := filepath.Join(t.TempDir(), "guidance")
	if err := storage.Atomic(resource, []byte("stable recovery guidance")); err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"repository": store.Subject["repository"], "pr": store.Subject["pr"], "task": value.Map{"id": "review", "instructions": "Review fixture"}, "skill": value.Map{"identity": "test:recovery", "resources": value.Map{"guidance": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": true, "skill_version": "fixture-v1", "passes": []any{}}}
	captured, err := tasks.CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := store.Start(ctx, captured, tasks.StartOptions{Run: "run", Cycle: "cycle"})
	if err != nil {
		t.Fatal(err)
	}
	oldID := value.String(value.Obj(initial["claim"])["id"])
	options := tasks.StartOptions{Run: "run", Cycle: "cycle", Recover: oldID}
	recovery := &RecoveryState{}
	// Cancellation while admission is occupied must leave the old claim intact.
	recovery.once.Do(func() { recovery.slot = make(chan struct{}, 1) })
	recovery.slot <- struct{}{}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := recovery.start(canceled, store, captured, options); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	<-recovery.slot
	// A rejected recovery must not consume the ID or replace its claim.
	wrongRun := options
	wrongRun.Run = "wrong-run"
	if _, err := recovery.start(ctx, store, captured, wrongRun); err == nil {
		t.Fatal("accepted wrong recovery run")
	}
	manifest, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	entry := value.Obj(value.Obj(manifest["entries"])[captured.Key])
	if value.Obj(entry["claim"])["id"] != oldID || len(value.List(entry["attempts"])) != 1 || recovery.consumed != "" {
		t.Fatal("failed admission changed recovery evidence", entry)
	}
	calls := 0
	managed := ManagedWorker{Store: store, Recovery: recovery, Start: options, Spec: func(context.Context, Request) (value.Map, error) { return spec, nil }, Worker: workerFunc(func(context.Context, Request) (Outcome, error) {
		calls++
		return Outcome{Accepted: true}, context.Canceled
	})}
	if _, err := managed.Execute(ctx, Request{ID: "review", Role: "reviewer"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	manifest, err = store.Read()
	if err != nil {
		t.Fatal(err)
	}
	entry = value.Obj(value.Obj(manifest["entries"])[captured.Key])
	newID := value.String(value.Obj(entry["claim"])["id"])
	attempts := value.List(entry["attempts"])
	if newID == "" || newID == oldID || len(attempts) != 2 || value.Obj(attempts[0])["status"] != "interrupted" || value.Obj(attempts[1])["status"] != "started" || managed.Start.Recover != oldID || recovery.consumed != oldID {
		t.Fatal("lost replacement claim after native cancellation", entry)
	}
	// The consumed old ID cannot authorize another invocation of the active claim.
	if _, err := managed.Execute(ctx, Request{ID: "review", Role: "reviewer"}); err == nil || calls != 1 {
		t.Fatal("replayed canceled native work", err, calls)
	}
	manifest, err = store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if value.Obj(value.Obj(value.Obj(manifest["entries"])[captured.Key])["claim"])["id"] != newID {
		t.Fatal("lost actual replacement recovery ID")
	}
}
