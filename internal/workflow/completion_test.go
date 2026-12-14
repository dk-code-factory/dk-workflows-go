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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
		check := Request{ID: tasks.CompletionAssignment(key, value.String(state["round"])), Role: "reviewer", Inputs: value.Map{"completion_only": true}}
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

func TestCompletionEndReviewFindingsBlockFinalizersAcrossSessions(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	primary, checks, finals := 0, 0, 0
	f.requestOverride = func(r Request) Request {
		r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{value.Map{"skill": "dk-workflows:dk-code-simplify", "schedule": "end"}}}}}
		r.Invocation.Options["finalizers"] = []any{value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}}
		r.Inputs = nil
		return r
	}
	f.configure = func(e *Engine, m *ManagedWorker) {
		base := m.Worker
		m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			out, err := base.Execute(ctx, r)
			if strings.Contains(r.ID, "/finalizers/") {
				finals++
			}
			if r.ReviewerPhase == "end" {
				if r.Inputs["completion_only"] == true {
					checks++
					out.Report["findings"] = []any{value.Map{"id": "followup-finding", "summary": "Required boundary invariant is violated"}}
				} else {
					primary++
					delete(out.Report, "checklist")
				}
				out.Original, _ = value.Canonical(out.Report)
				out.NativeReceipt["text"] = string(out.Original)
			}
			return recordCompletionFixture(t, f.loc, r, out), err
		})
	}
	if out, err := f.run(tasks.Continuation{}); err == nil || out.Complete || primary != 1 || finals != 0 {
		t.Fatal("unchecked end review released finalizer", out, err, primary, finals)
	}
	for n := 0; n < 2; n++ {
		f.reopen(t)
		out, err := f.run(tasks.Continuation{})
		if err == nil || out.Complete || !strings.Contains(err.Error(), "end reviewers reported findings") || primary != 1 || checks != 1 || finals != 0 || len(value.List(out.Report["findings"])) != 1 {
			t.Fatal("completion lost end findings or replayed work", out, err, primary, checks, finals)
		}
	}
	m, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for key, raw := range value.Obj(m["entries"]) {
		entry := value.Obj(raw)
		saved, err := f.store.Saved(entry)
		if err != nil {
			t.Fatal(err)
		}
		if len(value.List(value.Obj(saved["normalized"])["findings"])) != 0 {
			t.Fatal("primary original was rewritten")
		}
		report, err := f.store.Report(key, value.Obj(entry["result"]))
		if err != nil || len(value.List(report["findings"])) != 1 || len(value.List(report["completion_evidence"])) != 1 {
			t.Fatal("contributing check sources missing", report, err)
		}
	}
}
func TestCompletionDirectValidatorAppliesToDerivedFindings(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	sdk := workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
		report := completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{}})
		if r.Inputs["completion_only"] == true {
			report["findings"] = []any{value.Map{"summary": "New check finding needs verification"}}
		} else {
			delete(report, "checklist")
		}
		raw, _ := value.Canonical(report)
		out := Outcome{ID: r.ID, Complete: true, Report: report, Original: raw, Evidence: r.ID, NativeReceipt: value.Map{"taskId": r.ID, "text": string(raw), "cost": value.Map{"status": "completed"}}}
		return recordCompletionFixture(t, f.loc, r, out), nil
	})
	worker := ManagedWorker{Store: f.store, Worker: managedFixtureWorker(t, f.store, sdk), Spec: f.definition.Spec, Start: tasks.StartOptions{Run: f.id, Cycle: f.id}}
	calls := 0
	request := Request{ID: "direct", Role: "verifier", Invocation: config.Invocation{Instructions: "Verify and report every material concern", Options: value.Map{}}, Validate: func(report value.Map) error {
		calls++
		if len(value.List(report["findings"])) != 0 {
			return errors.New("finding verification is required")
		}
		return nil
	}}
	if out, err := worker.Execute(context.Background(), request); err != nil || out.Complete {
		t.Fatal(out, err)
	}
	out, err := worker.Execute(context.Background(), request)
	if err == nil || out.Complete || out.Report["complete"] != false || len(value.List(out.Report["findings"])) != 1 || calls < 2 {
		t.Fatal("direct completion bypassed current validator", out, err, calls)
	}
	if out, err = worker.Execute(context.Background(), request); err == nil || out.Complete {
		t.Fatal("reuse bypassed validator after accepted evidence", out, err)
	}
}
