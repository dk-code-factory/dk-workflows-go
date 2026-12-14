package workflow

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"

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
