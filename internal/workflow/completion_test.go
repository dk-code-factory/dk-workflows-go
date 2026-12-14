package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func completionFixtureReport(report value.Map) value.Map {
	if report["complete"] != true {
		return report
	}
	items := []any{}
	for _, raw := range value.List(tasks.CompletionChecklist()["items"]) {
		items = append(items, value.Map{"id": value.Obj(raw)["id"], "status": "completed", "evidence": []any{"offline assigned source/result fixture"}})
	}
	return value.Merge(report, value.Map{"checklist": items})
}

func TestCompletionMissingItemBlocksDependentsAndOnlyChecksPrimaryOnResume(t *testing.T) {
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	f.requestOverride = func(r Request) Request {
		r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}}}
		return r
	}
	primaryCalls, checks := 0, 0
	missing := true
	f.configure = func(e *Engine, m *ManagedWorker) {
		base := m.Worker
		m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			if strings.Contains(r.ID, "/completion/") {
				checks++
				report := completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{}})
				raw, _ := value.Canonical(report)
				return recordCompletionFixture(t, f.loc, r, Outcome{ID: r.ID, Complete: true, Report: report, Original: raw}), nil
			}
			primaryCalls++
			out, err := base.Execute(ctx, r)
			if missing && r.ID == f.id+"/0" {
				out.Report = value.Merge(out.Report, value.Map{})
				delete(out.Report, "checklist")
				out.Original, _ = value.Canonical(out.Report)
				out.NativeReceipt["text"] = string(out.Original)
			}
			return recordCompletionFixture(t, f.loc, r, out), err
		})
	}
	out, err := f.run(tasks.Continuation{})
	if err == nil || out.Complete || primaryCalls != 1 || checks != 0 {
		t.Fatal("missing checklist released dependent", out, err, primaryCalls, checks)
	}
	before, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	missing = false
	f.reopen(t)
	out, err = f.run(tasks.Continuation{})
	if err != nil || !out.Complete || checks != 1 || primaryCalls != 2 {
		t.Fatal("completion recovery replayed primary or lost dependent", out, err, primaryCalls, checks)
	}
	after, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for key, raw := range value.Obj(before["entries"]) {
		old := value.Obj(raw)
		now := value.Obj(value.Obj(after["entries"])[key])
		if !value.Equal(old["result"], now["result"]) || !value.Equal(old["attempts"], now["attempts"]) {
			t.Fatal("replaced primary originals/history")
		}
	}
	if !value.Equal(before["runs"], after["runs"]) { // The newly eligible dependent only joins its original cycle.
		b := value.Clone(before).(value.Map)
		a := value.Clone(after).(value.Map)
		for _, runs := range []value.Map{value.Obj(b["runs"]), value.Obj(a["runs"])} {
			for _, run := range runs {
				delete(value.Obj(run), "review_tasks")
			}
		}
		if !value.Equal(b["runs"], a["runs"]) {
			t.Fatal("completion replenished or consumed native allowances")
		}
	}
}

func TestCompletionUncertainCheckNeverReplaysOrAccepts(t *testing.T) {
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	f.configure = func(e *Engine, m *ManagedWorker) {
		base := m.Worker
		m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			if strings.Contains(r.ID, "/completion/") {
				return Outcome{Accepted: true}, errors.New("uncertain completion launch")
			}
			out, err := base.Execute(ctx, r)
			delete(out.Report, "checklist")
			out.Original, _ = value.Canonical(out.Report)
			out.NativeReceipt["text"] = string(out.Original)
			return recordCompletionFixture(t, f.loc, r, out), err
		})
	}
	if out, err := f.run(tasks.Continuation{}); err == nil || out.Complete {
		t.Fatal(out, err)
	}
	f.reopen(t)
	if out, err := f.run(tasks.Continuation{}); err == nil || out.Complete {
		t.Fatal(out, err)
	}
	before, _ := os.ReadFile(f.store.Manifest())
	f.reopen(t)
	if out, err := f.run(tasks.Continuation{Retry: true, Recover: "invented"}); err == nil || out.Complete {
		t.Fatal(out, err)
	}
	after, _ := os.ReadFile(f.store.Manifest())
	if string(before) != string(after) {
		t.Fatal("uncertain completion mutated or replayed")
	}
}

func TestCompletionCorruptResponseBlocksFreshSession(t *testing.T) {
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	f.configure = func(e *Engine, m *ManagedWorker) {
		base := m.Worker
		m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			out, err := base.Execute(ctx, r)
			if !strings.Contains(r.ID, "/completion/") {
				delete(out.Report, "checklist")
				out.Original, _ = value.Canonical(out.Report)
				out.NativeReceipt["text"] = string(out.Original)
			}
			return recordCompletionFixture(t, f.loc, r, out), err
		})
	}
	_, _ = f.run(tasks.Continuation{})
	f.reopen(t)
	out, err := f.run(tasks.Continuation{})
	if err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	manifest, _ := f.store.Read()
	for _, raw := range value.Obj(manifest["entries"]) {
		state := value.Obj(value.Obj(raw)["go_completion"])
		refs := value.List(state["checks"])
		if len(refs) == 0 {
			t.Fatal("missing check receipt")
		}
		path := filepath.Join(f.store.Root, "results", value.String(value.Obj(refs[0])["file"]))
		if err := storage.Atomic(path, []byte(`{"schema":99}`)); err != nil {
			t.Fatal(err)
		}
	}
	f.reopen(t)
	if out, err := f.run(tasks.Continuation{}); err == nil || out.Complete {
		t.Fatal("corrupted check accepted", out, err)
	}
}

func (f *lifecycleFixture) reopen(t *testing.T) {
	t.Helper()
	var err error
	f.control, err = tasks.OpenWorkflow(f.loc, f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	f.store = &tasks.Store{Root: f.store.Root, Subject: f.store.Subject}
	f.definition.Store = f.store
	if err = f.control.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func completionFixtureJSON(text string) string {
	report, err := value.Object([]byte(text))
	if err != nil {
		return text
	}
	raw, err := value.Canonical(completionFixtureReport(report))
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestCompletionTerminalAcceptanceGapDoesNotReplay(t *testing.T) {
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	primaryCalls, checks := 0, 0
	f.configure = func(e *Engine, m *ManagedWorker) {
		base := m.Worker
		m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			if strings.Contains(r.ID, "/completion/") {
				checks++
			} else {
				primaryCalls++
			}
			out, err := base.Execute(ctx, r)
			if !strings.Contains(r.ID, "/completion/") {
				delete(out.Report, "checklist")
				out.Original, _ = value.Canonical(out.Report)
				out.NativeReceipt["text"] = string(out.Original)
			}
			return recordCompletionFixture(t, f.loc, r, out), err
		})
	}
	_, _ = f.run(tasks.Continuation{})
	// Simulate a process disappearing after completion's durable native record,
	// before the workflow acceptance transaction can save its own outcome.
	manifest, _ := f.store.Read()
	for key, raw := range value.Obj(manifest["entries"]) {
		entry := value.Obj(raw)
		c := tasks.Capture{Key: key, Subject: f.store.Subject, Components: value.Obj(entry["components"]), Fingerprint: value.MustDigest(entry["components"]), Checklist: tasks.CompletionChecklist()}
		state, err := f.store.BeginCompletion(context.Background(), c)
		if err != nil {
			t.Fatal(err)
		}
		report := completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{}})
		original, _ := value.Canonical(report)
		check := Request{ID: tasks.CompletionAssignment(key, value.String(state["round"])), Inputs: value.Map{"completion_only": true}}
		native := recordCompletionFixture(t, f.loc, check, Outcome{Original: original})
		ok, err := f.store.FinishCompletion(context.Background(), c, value.String(state["round"]), original, report, native.NativeReceipt)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	f.reopen(t)
	out, err := f.run(tasks.Continuation{})
	if err != nil || !out.Complete || primaryCalls != 2 || checks != 0 {
		t.Fatal("replayed accepted work after record gap", out, err, primaryCalls, checks)
	}
}

func recordCompletionFixture(t *testing.T, loc storage.Locations, r Request, out Outcome) Outcome {
	t.Helper()
	if r.Inputs["completion_only"] != true {
		return out
	}
	id := tasks.ID()
	out.Evidence = id
	out.NativeReceipt = value.Map{"taskId": id, "provider": "codex", "agent": r.Role, "text": string(out.Original), "cost": value.Map{"taskId": id, "provider": "codex", "agent": r.Role, "status": "completed"}}
	if err := tasks.SaveNativeReceipt(context.Background(), loc, r.ID, out.NativeReceipt); err != nil {
		t.Fatal(err)
	}
	return out
}
