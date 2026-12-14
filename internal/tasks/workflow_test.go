package tasks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestWorkflowReopenTransitionsOriginalsAndRetryCeiling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := ID()
	reopen := func() *Workflow {
		w, err := OpenWorkflow(loc, id, "")
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := reopen()
	if err := w.Admit(ctx, "request-and-permissions"); err != nil {
		t.Fatal(err)
	}
	if _, err := reopen().Begin(ctx, "task", "assignment", true, 1); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"id":"task","complete":false,"error":"needs permission"}`)
	if err := reopen().Finish(ctx, "task", original, false, false); err != nil {
		t.Fatal(err)
	}
	if err := reopen().Transition(ctx, "blocked"); err != nil {
		t.Fatal(err)
	}
	if err := reopen().Admit(ctx, "request-and-permissions"); err == nil {
		t.Fatal("blocked workflow silently restarted")
	}
	if err := reopen().Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err := reopen().Admit(ctx, "changed permissions"); err == nil {
		t.Fatal("permissions replaced")
	}
	if err := reopen().Admit(ctx, "request-and-permissions"); err != nil {
		t.Fatal(err)
	}
	if _, err := reopen().Begin(ctx, "task", "assignment", true, 1); err == nil {
		t.Fatal("blocked task silently retried")
	}
	retry := WithContinuation(ctx, Continuation{Retry: true})
	if _, err := reopen().Begin(retry, "task", "assignment", true, 1); err != nil {
		t.Fatal(err)
	}
	if err := reopen().Finish(ctx, "task", []byte(`{"complete":false}`), false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := reopen().Begin(retry, "task", "assignment", true, 1); err == nil {
		t.Fatal("retry budget replenished")
	}
	b, err := os.ReadFile(filepath.Join(w.Root, "outcomes", value.Hash(original)+".json"))
	if err != nil || string(b) != string(original) {
		t.Fatal("original lost", err)
	}
	control, err := storage.Read(filepath.Join(w.Root, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.Obj(control["tasks"])["task"])
	if value.Int(row["retries"]) != 1 || len(value.List(row["attempts"])) != 1 {
		t.Fatal("consumed attempts lost", row)
	}
}

func TestWorkflowInterruptedEffectsAndDurableStop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, err := OpenWorkflow(storage.Locations{Home: t.TempDir()}, ID(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Admit(ctx, "request"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Begin(ctx, "native", "assignment", false, -1); err != nil {
		t.Fatal(err)
	}
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	} // owner lock is the caller's responsibility
	if err = w.Admit(ctx, "request"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Begin(ctx, "native", "assignment", false, -1); err == nil {
		t.Fatal("uncertain work replayed")
	}
	if _, err = w.Begin(WithContinuation(ctx, Continuation{Recover: "original-claim"}), "native", "assignment", false, -1); err != nil {
		t.Fatal(err)
	}
	if err = w.Transition(ctx, "canceled"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Begin(ctx, "unrelated", "assignment", false, -1); err == nil {
		t.Fatal("work admitted after stop")
	}
	if err = w.Finish(ctx, "native", []byte(`{"complete":false,"evidence":"native-receipt"}`), false, true); err != nil {
		t.Fatal(err)
	}
	if err = w.Transition(ctx, "succeeded"); err == nil {
		t.Fatal("cancellation overwritten")
	}
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err = w.Admit(ctx, "request"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Begin(WithContinuation(ctx, Continuation{Recover: "receipt"}), "native", "assignment", true, -1); err == nil {
		t.Fatal("external controller replayed without reconciliation")
	}
}

func TestWorkflowCompletedReferencesAndCorruptionFailClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, err := OpenWorkflow(storage.Locations{Home: t.TempDir()}, ID(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Admit(ctx, "request"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Begin(ctx, "task", "assignment", true, 1); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"complete":true,"report":{"evidence":["original"]}}`)
	if err = w.Finish(ctx, "task", raw, true, false); err != nil {
		t.Fatal(err)
	}
	saved, err := w.Begin(ctx, "task", "assignment", true, 1)
	if err != nil || string(saved) != string(raw) {
		t.Fatal(string(saved), err)
	}
	if _, err = w.Begin(ctx, "task", "changed assignment", true, 1); err == nil {
		t.Fatal("stale task reused")
	}
	if err = storage.Atomic(filepath.Join(w.Root, "outcomes", value.Hash(raw)+".json"), []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Begin(ctx, "task", "assignment", true, 1); err == nil {
		t.Fatal("corrupt result reused")
	}
	if err = storage.Atomic(filepath.Join(w.Root, "control.json"), []byte(`{"schema":99}`)); err != nil {
		t.Fatal(err)
	}
	if err = w.Resume(ctx); err == nil {
		t.Fatal("damaged state reset")
	}
}
