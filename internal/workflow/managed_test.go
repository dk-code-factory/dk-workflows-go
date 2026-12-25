package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestManagedLeafReusesActualTerminalReceipt(t *testing.T) {
	t.Parallel()
	store, e := tasks.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "https://github.com/o/r/pull/1", "")
	if e != nil {
		t.Fatal(e)
	}
	resource := filepath.Join(t.TempDir(), "guidance")
	if e = storage.Atomic(resource, []byte("leaf semantic guidance")); e != nil {
		t.Fatal(e)
	}
	spec := value.Map{"repository": store.Subject["repository"], "pr": store.Subject["pr"], "task": value.Map{"id": "review", "instructions": "Assess supplied code"}, "skill": value.Map{"identity": "dk-workflows-go:review", "resources": value.Map{"guidance": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": true, "skill_version": "go-leaf-0.1.0", "passes": []any{}}}
	var calls atomic.Int32
	worker := workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
		calls.Add(1)
		original := []byte(`{"complete":true,"findings":[],"evidence":["source"]}`)
		return recordManagedFixture(t, store, r, Outcome{ID: r.ID, Complete: true, Evidence: "sdk-task-1", Original: original, NativeReceipt: value.Map{"taskId": "sdk-task-1", "text": string(original), "cost": value.Map{"status": "completed"}}, Report: value.Map{"complete": true, "findings": []any{}, "evidence": []any{"source"}}}), nil
	})
	managed := ManagedWorker{Store: store, Worker: worker, Spec: func(context.Context, Request) (value.Map, error) { return spec, nil }}
	request := Request{ID: "review", Role: "reviewer"}
	first, e := managed.Execute(context.Background(), request)
	if e != nil || !first.Complete || first.Reused {
		t.Fatal(first, e)
	}
	reopened := managed
	reopened.Store = &tasks.Store{Root: store.Root, Subject: store.Subject}
	second, e := reopened.Execute(context.Background(), request)
	if e != nil || !second.Complete || !second.Reused || calls.Load() != 1 {
		t.Fatal(second, e, calls.Load())
	}
}

func TestManagedPRPostNativeFreshness(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"slow unchanged", "changed", "parent canceled"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			store, err := tasks.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "https://github.com/o/r/pull/1", "")
			if err != nil {
				t.Fatal(err)
			}
			guidance := filepath.Join(t.TempDir(), "guidance")
			if err := storage.Atomic(guidance, []byte("Review the assigned PR head.")); err != nil {
				t.Fatal(err)
			}
			spec := value.Map{
				"repository": store.Subject["repository"], "pr": store.Subject["pr"], "task": value.Map{"id": "review", "instructions": "Review the assigned PR head."},
				"skill":        value.Map{"identity": "dk-workflows-go:review", "resources": value.Map{"guidance": guidance}},
				"instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true,
				"native_review": value.Map{"schema": 2, "required": true, "skill_version": "go-leaf-0.1.0", "passes": []any{}},
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			original := []byte(`{"complete":true,"findings":[],"evidence":["head"]}`)
			nativeErr := errors.New("originating native failure")
			calls := 0
			worker := managedFixtureWorker(t, store, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
				calls++
				out := Outcome{ID: r.ID, Complete: true, Evidence: "sdk-task", Original: original,
					NativeReceipt: value.Map{"taskId": "sdk-task", "cost": value.Map{"status": "completed"}},
					Report:        value.Map{"complete": true, "findings": []any{}, "evidence": []any{"head"}}}
				if scenario == "parent canceled" {
					return out, nativeErr
				}
				return out, nil
			}))
			managed := ManagedWorker{Store: store, Worker: worker, Spec: func(call context.Context, _ Request) (value.Map, error) {
				if calls == 0 {
					return spec, nil
				}
				deadline, ok := call.Deadline()
				if !ok || time.Until(deadline) <= recordGrace || time.Until(deadline) > livePRFreshnessTimeout || call.Value(nativeReuseOnlyKey{}) != true {
					t.Fatal("post-native PR observation needs its own deadline and reuse-only prerequisites")
				}
				switch scenario {
				case "parent canceled":
					cancel()
					if call.Err() != context.Canceled {
						t.Fatal("post-native PR observation is detached from the active parent", call.Err())
					}
					return nil, call.Err()
				case "changed":
					return value.Merge(spec, value.Map{"inputs": value.Map{"head": "different"}}), nil
				default:
					timer := time.NewTimer(recordGrace + 100*time.Millisecond)
					defer timer.Stop()
					select {
					case <-timer.C:
						return spec, nil
					case <-call.Done():
						return nil, call.Err()
					}
				}
			}}
			out, err := managed.Execute(ctx, Request{ID: "review", Role: "reviewer"})
			if calls != 1 || string(out.Original) != string(original) {
				t.Fatal("native work was repeated or its original bytes changed", calls, out, err)
			}
			if scenario == "slow unchanged" {
				if err != nil || !out.Complete || out.NativeEvidence["original_sha256"] != value.Hash(original) {
					t.Fatal("slow unchanged PR did not accept its original result", out, err)
				}
				return
			}
			if out.Complete || err == nil || out.Report["freshness"] != "needs-refresh" {
				t.Fatal("changed or canceled PR was accepted", out, err)
			}
			if scenario == "parent canceled" && (!errors.Is(err, nativeErr) || !errors.Is(err, context.Canceled)) {
				t.Fatal("post-native cancellation lost the original failure", err)
			}
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			entries := value.Obj(manifest["entries"])
			if len(entries) != 1 {
				t.Fatal("expected only the original native entry", entries)
			}
			for _, raw := range entries {
				entry := value.Obj(raw)
				ref := value.Obj(value.Obj(entry["claim"])["stale_result"])
				saved, err := storage.Read(filepath.Join(store.Root, "results", value.String(ref["file"])))
				if err != nil || entry["result"] != nil || saved["original_sha256"] != value.Hash(original) || !value.Equal(saved["native_receipt"], out.NativeReceipt) {
					t.Fatal("the original receipt was lost or became reusable", err, entry)
				}
			}
		})
	}
}

func TestManagedCheckpointUsesLatestCycleOwnedByRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLifecycleFixture(t)
	resource := filepath.Join(t.TempDir(), "resource")
	if err := storage.Atomic(resource, []byte("original")); err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"repository": f.store.Subject["repository"], "pr": f.store.Subject["pr"], "task": value.Map{"id": "shared", "instructions": "Check source"}, "skill": value.Map{"identity": "test:review", "resources": value.Map{"guide": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true}
	c, err := tasks.CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"original", "other"} {
		start, err := f.store.Start(ctx, c, tasks.StartOptions{Run: run, Cycle: run + "-cycle"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.store.Finish(ctx, c, value.String(value.Obj(start["claim"])["id"]), []byte(`{"complete":false}`), value.Map{"complete": false}, "failed"); err != nil {
			t.Fatal(err)
		}
	}
	worker := ManagedWorker{Store: f.store, Start: tasks.StartOptions{Run: "original"}}
	row := value.Map{"state": "blocked", "consumed": value.Map{"managed_key": c.Key}}
	if _, err = worker.checkCheckpoint(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}), row); err != nil {
		t.Fatal("lost original cycle after a shared-key attempt", err)
	}
}
