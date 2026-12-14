package tasks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestWorkflowPolicyObservationsRetainDurableControl(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc, id := storage.Locations{Home: t.TempDir()}, ID()
	w, err := CreateWorkflow(ctx, loc, id, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.Root, "control.json")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.PolicyControl(ctx, func(m value.Map) error { return nil }); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("observation replaced unchanged durable control", err)
	}
	if err = w.PolicyControl(ctx, func(m value.Map) error {
		m["policy_evidence"] = value.Map{"answer": "retained interpretation"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	changed, err := os.Stat(path)
	if err != nil || os.SameFile(after, changed) {
		t.Fatal("new evidence did not replace durable control", err)
	}
	reopened, err := OpenWorkflow(loc, id, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = reopened.InspectPolicies(ctx, func(m value.Map) error {
		if value.String(value.Obj(m["policy_evidence"])["answer"]) != "retained interpretation" {
			t.Fatal("new evidence was not retained after reopen")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = storage.Atomic(path, []byte(`{"schema":99}`)); err != nil {
		t.Fatal(err)
	}
	called := false
	if err = reopened.PolicyControl(ctx, func(m value.Map) error { called = true; return nil }); err == nil || called {
		t.Fatal("unchanged observation bypassed corrupt-control validation", err)
	}
}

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
	if _, err := CreateWorkflow(ctx, loc, id, ""); err != nil {
		t.Fatal(err)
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
	w, err := CreateWorkflow(ctx, storage.Locations{Home: t.TempDir()}, ID(), "")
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
	w, err := CreateWorkflow(ctx, storage.Locations{Home: t.TempDir()}, ID(), "")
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

func TestWorkflowMutatorsNeverRecreateLostHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := ID()
	w, err := CreateWorkflow(ctx, loc, id, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Admit(ctx, "request"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Begin(ctx, "task", "assignment", true, 1); err != nil {
		t.Fatal(err)
	}
	if err = w.Finish(ctx, "task", []byte(`{"complete":true}`), true, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.Root, "control.json")
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func() error{
		"admit":            func() error { return w.Admit(ctx, "request") },
		"transition":       func() error { return w.Transition(ctx, "canceled") },
		"check":            func() error { _, err := w.Check(ctx, "task", "assignment", true, 1); return err },
		"begin":            func() error { _, err := w.Begin(ctx, "task", "assignment", true, 1); return err },
		"observe":          func() error { _, err := w.BeginObservation(ctx, "task", "assignment", value.Map{}); return err },
		"finish":           func() error { return w.Finish(ctx, "task", []byte(`{}`), true, false) },
		"finish-run":       func() error { return w.FinishRun(ctx, "succeeded", []byte(`{}`)) },
		"resume":           func() error { return w.Resume(ctx) },
		"native-admission": func() error { return w.NativeAdmission(ctx, "task", "key", "claim") },
		"before-admission": func() error { return w.ContinueBeforeAdmission(ctx, "task", value.Map{}) },
		"live-check":       func() error { _, err := w.RequiresLiveChecks(ctx); return err },
		"initial-create":   func() error { _, err := CreateWorkflow(ctx, loc, id, ""); return err },
	} {
		t.Run(name, func(t *testing.T) {
			// Keep serial: cases share missing history and must detect any individual mutator recreating it.
			if err := mutate(); err == nil {
				t.Fatal("lost history accepted")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("control recreated", err)
			}
		})
	}
}

func TestWorkflowObservationInterruptionExceptionDoesNotAdmitMutations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, err := CreateWorkflow(ctx, storage.Locations{Home: t.TempDir()}, ID(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Admit(ctx, "request"); err != nil {
		t.Fatal(err)
	}
	evidence := value.Map{"live_check": "ci"}
	if _, err = w.BeginObservation(ctx, "ci", "observation", evidence); err != nil {
		t.Fatal(err)
	}
	recovery := WithContinuation(ctx, Continuation{Retry: true, Recover: "arbitrary"})
	if _, err = w.Check(recovery, "ci", "observation", true, -1); err == nil {
		t.Fatal("generic controller admitted interruption")
	}
	if _, err = w.Begin(recovery, "ci", "observation", true, -1, evidence); err == nil {
		t.Fatal("generic controller replayed interruption")
	}
	if err = w.Transition(ctx, "canceled"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.CheckObservation(ctx, "ci", "observation"); err == nil {
		t.Fatal("read-only admission bypassed whole-workflow stop")
	}
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err = w.Admit(ctx, "request"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.CheckObservation(ctx, "ci", "observation"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.BeginObservation(ctx, "ci", "observation", evidence); err != nil {
		t.Fatal(err)
	}
	if err = w.Finish(ctx, "ci", []byte(`{"complete":true}`), true, false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"mutation", "managed-native"} {
		consumed := value.Map{}
		if id == "managed-native" {
			consumed["managed_key"] = "retained-original"
		}
		if _, err = w.Begin(ctx, id, "assignment", true, -1, consumed); err != nil {
			t.Fatal(err)
		}
		if _, err = w.CheckObservation(recovery, id, "assignment"); err == nil {
			t.Fatal("observation exception admitted uncertain work", id)
		}
		if _, err = w.BeginObservation(recovery, id, "assignment", evidence); err == nil {
			t.Fatal("observation replayed uncertain work", id)
		}
	}
	retained, err := storage.Read(filepath.Join(w.Root, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	for id, raw := range value.Obj(retained["tasks"]) {
		row := value.Obj(raw)
		if row["retry_limit"] != nil || value.Int(row["retries"]) != 0 {
			t.Fatal("native/controller omitted budgets changed", id, row)
		}
	}
}

func TestWorkflowCorruptRefreshAuthorizationBlocksContinuation(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"cycle", "authorization"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, err := CreateWorkflow(ctx, storage.Locations{Home: t.TempDir()}, ID(), "")
			if err != nil {
				t.Fatal(err)
			}
			if err = w.Admit(ctx, "request"); err != nil {
				t.Fatal(err)
			}
			if _, err = w.Begin(ctx, "task", "assignment", true, 1); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(w.Root, "control.json")
			control, err := storage.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			if field == "cycle" {
				control["refresh_cycle"] = 7
			} else {
				value.Obj(value.Obj(control["tasks"])["task"])["authorization"] = value.Map{"refresh_cycle": "unsupported"}
			}
			if err = storage.Write(path, control); err != nil {
				t.Fatal(err)
			}
			if _, err = w.Check(ctx, "task", "assignment", true, 1); err == nil {
				t.Fatal("damaged refresh identity admitted continuation")
			}
			retained, err := storage.Read(path)
			if err != nil || !value.Equal(control, retained) {
				t.Fatal("damaged evidence was rewritten", retained, err)
			}
		})
	}
}
