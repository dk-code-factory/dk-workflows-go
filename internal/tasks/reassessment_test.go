package tasks

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestTaskReassessmentBudgetAndReplay(t *testing.T) {
	t.Parallel()
	s, spec, _ := testStore(t)
	ctx := t.Context()
	value.Obj(spec["task"])["id"] = "alternatives-assessment-fix-review"
	value.Obj(spec["options"])["alternatives"] = value.Map{"stage": "assessment", "owner": "dk-workflows:dk-pr-fix"}
	spec["native_review"] = value.Map{"schema": 2, "required": false}
	capture := func(spec value.Map) Capture {
		t.Helper()
		c, err := CaptureSpec(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	run := func(c Capture, cycle string) string {
		t.Helper()
		result, err := s.Start(ctx, c, StartOptions{Run: "run", Cycle: cycle})
		if err != nil || result["action"] != "invoke" {
			t.Fatal(result, err)
		}
		return value.String(value.Obj(result["claim"])["id"])
	}
	finish := func(c Capture, id string) {
		t.Helper()
		if _, err := s.Finish(ctx, c, id, []byte("done"), value.Map{"complete": true}, "complete"); err != nil {
			t.Fatal(err)
		}
	}
	original := capture(spec)
	finish(original, run(original, "one"))
	value.Obj(spec["task"])["instructions"] = "material change"
	if _, err := s.Start(ctx, capture(spec), StartOptions{Run: "run", Cycle: "two"}); err == nil {
		t.Fatal("automatic reassessment")
	}
	path := filepath.Join(t.TempDir(), "request.json")
	artifact := value.Map{"id": "request-1", "source": "chat:1", "instruction": "reassess changed plan", "origin": "user", "skill": "dk-workflows:dk-pr-review-alternatives"}
	if err := storage.Write(path, artifact); err != nil {
		t.Fatal(err)
	}
	request := value.Map{"request_id": "request-1", "source": path, "authorization": artifact["instruction"]}
	if _, err := s.PrepareReassessment(ctx, spec, value.Merge(request, value.Map{"authorization": "different"})); err == nil {
		t.Fatal("different instruction")
	}
	next, err := s.PrepareReassessment(ctx, spec, request)
	if err != nil {
		t.Fatal(err)
	}
	c := capture(next)
	for _, bad := range []StartOptions{{Run: "other", Cycle: "two"}, {Run: "run"}, {Run: "run", Cycle: "one"}, {Run: "run", Cycle: "one", CIRepair: true}} {
		if _, err = s.Start(ctx, c, bad); err == nil {
			t.Fatal(bad)
		}
	}
	claim := run(c, "two")
	s = &Store{s.Root, s.Subject}
	replay, err := s.PrepareReassessment(ctx, spec, request)
	if err != nil || !value.Equal(next, replay) {
		t.Fatal(err)
	}
	if r, err := s.Start(ctx, c, StartOptions{Run: "run", Cycle: "two"}); err != nil || r["action"] != "recover_required" {
		t.Fatal(r, err)
	}
	finish(c, claim)
	if r, err := s.Start(ctx, c, StartOptions{Run: "run", Cycle: "two"}); err != nil || r["action"] != "reuse" {
		t.Fatal(r, err)
	}
	if _, err = s.Start(ctx, c, StartOptions{Run: "run", Cycle: "three", Fresh: true}); err == nil {
		t.Fatal("reused authorization")
	}
	if _, err = s.Start(ctx, original, StartOptions{Run: "run", Cycle: "three"}); err == nil {
		t.Fatal("dropped authorization")
	}
	if err = storage.Write(path, value.Merge(artifact, value.Map{"source": "different"})); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Start(ctx, c, StartOptions{Run: "run", Cycle: "two"}); err == nil {
		t.Fatal("changed artifact")
	}
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if !value.Equal(value.Obj(value.Obj(m["runs"])["run"])["cycles"], []any{"one", "two"}) {
		t.Fatal("unexpected spending")
	}
}

func TestReassessmentSupersessionAndEvidence(t *testing.T) {
	t.Parallel()
	s, spec, _ := testStore(t)
	ctx := t.Context()
	value.Obj(spec["task"])["id"] = "alternatives-comparison-fix-review"
	value.Obj(spec["options"])["alternatives"] = value.Map{"stage": "comparison", "owner": "dk-workflows:dk-pr-fix"}
	spec["native_review"] = value.Map{"schema": 2, "required": false}
	capture := func(spec value.Map) Capture {
		t.Helper()
		c, err := CaptureSpec(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	execute := func(c Capture, cycle, status string) string {
		t.Helper()
		start, err := s.Start(ctx, c, StartOptions{Run: "r", Cycle: cycle})
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.Finish(ctx, c, value.String(value.Obj(start["claim"])["id"]), []byte("output"), value.Map{"complete": status == "complete"}, status)
		if err != nil {
			t.Fatal(err)
		}
		return value.String(result["result"])
	}
	original := execute(capture(spec), "base", "complete")
	grant := func(id, origin string) value.Map {
		t.Helper()
		path := filepath.Join(t.TempDir(), "request.json")
		if err := storage.Write(path, value.Map{"id": id, "source": "chat", "instruction": "redo", "skill": "dk-workflows:dk-pr-review-alternatives", "origin": origin}); err != nil {
			t.Fatal(err)
		}
		return value.Map{"request_id": id, "source": path, "authorization": "redo"}
	}
	if _, err := s.PrepareReassessment(ctx, spec, grant("bad", "repository")); err == nil {
		t.Fatal("accepted repository instruction")
	}
	first := grant("a", "user")
	a, err := s.PrepareReassessment(ctx, spec, first)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := s.PrepareReassessment(ctx, spec, grant("stale", "user"))
	if err != nil {
		t.Fatal(err)
	}
	changed := value.Clone(a).(value.Map)
	value.Obj(changed["task"])["instructions"] = "changed after approval"
	if _, err = s.Start(ctx, capture(changed), StartOptions{Run: "r", Cycle: "a"}); err == nil {
		t.Fatal("accepted changed assignment")
	}
	execute(capture(a), "a", "incomplete")
	if _, err = s.Start(ctx, capture(stale), StartOptions{Run: "r", Cycle: "b"}); err == nil {
		t.Fatal("accepted stale approval")
	}
	b, err := s.PrepareReassessment(ctx, spec, grant("b", "user"))
	if err != nil {
		t.Fatal(err)
	}
	execute(capture(b), "b", "complete")
	if _, err = s.PrepareReassessment(ctx, spec, first); err == nil {
		t.Fatal("superseded grant replayed")
	}
	if err = os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Start(ctx, capture(b), StartOptions{Run: "r", Cycle: "b"}); err == nil {
		t.Fatal("lost original evidence")
	}
}
