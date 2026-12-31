package tasks

import (
	"math"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestTaskProgressAndResult(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, c, id := taskCheckFixture(t, true, 2)
	progress := value.Map{"step": "examined"}
	primary := value.Map{"complete": true, "findings": []any{"first"}}
	record := func(v any) (value.Map, error) {
		return s.FinishWithProgress(ctx, c, id, []byte("original"), primary, "complete", nil, v)
	}
	pending, err := record(progress)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := record(progress); err != nil || !value.Equal(replay, pending) {
		t.Fatal(replay, err)
	}
	if _, err = record("changed"); err == nil {
		t.Fatal("changed retained progress")
	}
	followup := checklistReport(true)
	followup["findings"] = []any{"second"}
	if _, err = s.SubmitChecklist(ctx, c, id, value.String(pending["round"]), []byte("second"), followup); err != nil {
		t.Fatal(err)
	}
	s = &Store{s.Root, s.Subject}
	for _, section := range []string{"normalized", "original", "findings", "checklist"} {
		result, err := s.Result(c.Key, section)
		if err != nil {
			t.Fatal(err)
		}
		switch section {
		case "normalized", "findings":
			findings := result["findings"]
			if section == "normalized" {
				findings = value.Obj(result[section])["findings"]
			}
			if !value.Equal(findings, []any{"first", "second"}) || len(value.List(result["sources"])) != 2 {
				t.Fatal(result)
			}
		case "original":
			if result["original"] != "original" {
				t.Fatal(result)
			}
		case "checklist":
			if !value.Equal(value.Obj(result["checklist"])["latest_report"], followup) {
				t.Fatal(result)
			}
		}
	}
	next, err := s.Start(ctx, c, StartOptions{Run: "run", Cycle: "two", Fresh: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.FinishWithProgress(ctx, c, value.String(value.Obj(next["claim"])["id"]), []byte("new"), checklistReport(true), "complete", nil, "next"); err != nil {
		t.Fatal(err)
	}
	page, err := s.Progress("run", 0, 1)
	if err != nil || page["next"] != 1 || page["total"] != 2 || !value.Equal(page["records"], []any{value.Map{"claim": id, "value": progress}}) {
		t.Fatal(page, err)
	}
	page, err = s.Progress("run", 1, 1)
	if err != nil || page["next"] != nil || value.Obj(value.List(page["records"])[0])["value"] != "next" {
		t.Fatal(page, err)
	}
	if page, err = s.Progress("run", math.MaxInt, 100); err != nil || len(value.List(page["records"])) != 0 {
		t.Fatal(page, err)
	}
	if _, err = s.Progress("run", 0, 101); err == nil {
		t.Fatal("unbounded page")
	}
}

func TestTaskProgressRequiresRun(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	start, err := s.Start(t.Context(), c, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	claim := value.String(value.Obj(start["claim"])["id"])
	if _, err = s.FinishWithProgress(t.Context(), c, claim, []byte("ok"), value.Map{"complete": true}, "complete", nil, "done"); err == nil {
		t.Fatal("accepted progress without run")
	}
	if value.Obj(checkEntry(t, s, c)["claim"])["id"] != claim {
		t.Fatal("lost original claim")
	}
}

func TestTaskActiveBinding(t *testing.T) {
	t.Parallel()
	s, spec, _ := testStore(t)
	spec["native_review"] = value.Map{"schema": 2, "required": true, "skill_version": "test-1", "passes": []any{}}
	c, err := CaptureSpec(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	start, err := s.Start(t.Context(), c, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(value.Obj(start["claim"])["id"])
	result, err := s.ActiveBinding(c, id)
	if err != nil || value.Obj(result["binding"])["claim"] != id {
		t.Fatal(result, err)
	}
	if _, err = s.ActiveBinding(c, "wrong"); err == nil {
		t.Fatal("accepted wrong claim")
	}
	c.Fingerprint = "other"
	if _, err = s.ActiveBinding(c, id); err == nil {
		t.Fatal("accepted stale capture")
	}
}

func TestTaskLinkedProgressStatus(t *testing.T) {
	t.Parallel()
	pr, owner, spec, id := developmentBudgetFixture(t)
	ctx := t.Context()
	c := developmentBudgetCapture(t, spec, "work")
	start, err := pr.Start(ctx, c, StartOptions{Run: id, Cycle: "first"})
	if err != nil {
		t.Fatal(err)
	}
	active, err := pr.Status(id)
	if err != nil || len(value.List(active["unfinished"])) != 1 {
		t.Fatal(active, err)
	}
	if _, err = pr.FinishWithProgress(ctx, c, value.String(value.Obj(start["claim"])["id"]), []byte("primary"), value.Map{"complete": true}, "complete", nil, "done"); err != nil {
		t.Fatal(err)
	}
	reopened := &Store{Root: pr.Root, Subject: pr.Subject}
	status, err := reopened.Status("")
	if err != nil {
		t.Fatal(err)
	}
	runs := value.Obj(status["runs"])
	state := value.Obj(runs[id])
	if len(runs) != 1 || state["progress_count"] != 1 || state["cycle"] != "first" || value.Int(value.Obj(state["review_budget"])["used"]) != 1 || len(value.List(status["unfinished"])) != 0 {
		t.Fatal(status)
	}
	if _, err = reopened.Status("other"); err == nil {
		t.Fatal("exposed unrelated owner run")
	}
	if page, err := reopened.Progress(id, 0, 20); err != nil || page["total"] != 1 {
		t.Fatal(page, err)
	}
	if page, err := owner.Progress(id, 0, 20); err != nil || page["total"] != 0 {
		t.Fatal(page, err)
	}
}
