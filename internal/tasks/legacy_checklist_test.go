package tasks

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func taskCheckFixture(t *testing.T, required bool, max int) (*Store, Capture, string) {
	t.Helper()
	s, spec, base := testStore(t)
	spec["checklist"] = value.Map{"required": required, "max_checks": max}
	c, err := CaptureSpec(t.Context(), spec)
	if err != nil || c.Fingerprint != base.Fingerprint || c.Key != base.Key {
		t.Fatal(c, err)
	}
	start, err := s.Start(t.Context(), c, StartOptions{Run: "run", Cycle: "cycle"})
	if err != nil || !value.Equal(start["checklist"], c.TaskContract) {
		t.Fatal(start, err)
	}
	return s, c, value.String(value.Obj(start["claim"])["id"])
}

func checkEntry(t *testing.T, s *Store, c Capture) value.Map {
	t.Helper()
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	return value.Obj(value.Obj(m["entries"])[c.Key])
}

func TestTaskChecklistResumeAndRefresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, c, id := taskCheckFixture(t, true, 3)
	primary := value.Map{"complete": true, "findings": []any{"primary"}}
	finish := func() value.Map {
		r, err := s.Finish(ctx, c, id, []byte("primary"), primary, "complete")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := finish()
	before := checkEntry(t, s, c)
	s = &Store{Root: s.Root, Subject: s.Subject}
	if r, err := s.Start(ctx, c, StartOptions{Fresh: true}); err != nil || !value.Equal(r, first) || !value.Equal(finish(), first) || r["action"] != "recheck" {
		t.Fatal(r, err)
	}
	if _, err := s.Start(ctx, c, StartOptions{ReuseOnly: true}); err == nil {
		t.Fatal("allowed reuse with pending checks")
	}
	report := checklistReport(false)
	report["findings"] = []any{"primary", "supplemental"}
	submit := func() value.Map {
		r, err := s.SubmitChecklist(ctx, c, id, value.String(first["round"]), []byte("partial"), report)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	second := submit()
	if value.Int(second["check_number"]) != 2 || second["round"] == first["round"] {
		t.Fatal(second)
	}
	if _, err := s.SubmitChecklist(ctx, c, id, value.String(first["round"]), []byte("different"), report); err == nil {
		t.Fatal("overwrote prior response")
	}
	done, err := s.SubmitChecklist(ctx, c, id, value.String(second["round"]), []byte("done"), checklistReport(true))
	if err != nil || done["checklist_complete"] != true || !value.Equal(submit(), second) {
		t.Fatal(done, err)
	}
	if r, err := s.Start(ctx, c, StartOptions{ReuseOnly: true}); err != nil || r["action"] != "reuse" {
		t.Fatal(r, err)
	}
	c.TaskContract["max_checks"] = 5
	r, err := s.Start(ctx, c, StartOptions{})
	if err != nil || r["action"] != "recheck" || value.Int(r["check_number"]) != 1 {
		t.Fatal(r, err)
	}
	after := checkEntry(t, s, c)
	if !value.Equal(before["attempts"], after["attempts"]) || !value.Equal(before["result"], after["result"]) {
		t.Fatal("replaced primary")
	}
	merged, err := s.Report(c.Key, value.Obj(after["result"]))
	if err != nil || !value.Equal(merged["findings"], []any{"primary", "supplemental"}) {
		t.Fatal(merged, err)
	}
	refs := value.List(merged["completion_evidence"])
	if len(refs) != 1 {
		t.Fatal(refs)
	}
	path := filepath.Join(s.Root, "results", value.String(value.Obj(refs[0])["file"]))
	if err = os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SubmitChecklist(ctx, c, id, value.String(r["round"]), []byte("done"), checklistReport(true)); err == nil {
		t.Fatal("accepted damaged earlier evidence")
	}
	if _, err = s.Start(ctx, c, StartOptions{}); err == nil {
		t.Fatal("resumed damaged evidence")
	}
}

func TestTaskChecklistExhaustion(t *testing.T) {
	t.Parallel()
	for _, required := range []bool{true, false} {
		for _, max := range []int{1, 2, 3, 5} {
			t.Run(fmt.Sprintf("%t-%d", required, max), func(t *testing.T) {
				t.Parallel()
				s, c, id := taskCheckFixture(t, required, max)
				ctx := t.Context()
				r, err := s.Finish(ctx, c, id, []byte("primary"), value.Map{"complete": true}, "complete")
				if err != nil {
					t.Fatal(err)
				}
				for i := 1; i <= max; i++ {
					if value.Int(r["check_number"]) != i {
						t.Fatal(r)
					}
					r, err = s.SubmitChecklist(ctx, c, id, value.String(r["round"]), []byte("partial"), checklistReport(false))
					if err != nil {
						t.Fatal(err)
					}
				}
				d := s.Describe(c, checkEntry(t, s, c))
				if d["reusable"] != !required || d["checklist_complete"] != false || len(value.List(d["omissions"])) != 4 || d["attempts"] != 1 {
					t.Fatal(d)
				}
				next, err := s.Start(ctx, c, StartOptions{})
				if err != nil || required && !value.Equal(next, r) || !required && next["action"] != "reuse" {
					t.Fatal(next, err)
				}
			})
		}
	}
}

func TestTaskChecklistOriginalBinding(t *testing.T) {
	t.Parallel()
	s, c, id := taskCheckFixture(t, true, 2)
	ctx := t.Context()
	invalid := checklistReport(true)
	value.Obj(value.List(invalid["checklist"])[0])["evidence"] = []any{" "}
	if _, err := s.Finish(ctx, c, id, []byte("primary"), invalid, "complete"); err == nil {
		t.Fatal("accepted invalid evidence")
	}
	r, err := s.Finish(ctx, c, id, []byte("primary"), value.Map{"complete": true}, "complete")
	if err != nil {
		t.Fatal(err)
	}
	round := value.String(r["round"])
	changed := c
	changed.Fingerprint = "changed"
	managed := c
	managed.Checklist = CompletionChecklist()
	for _, bad := range []struct {
		c            Capture
		claim, round string
	}{{changed, id, round}, {managed, id, round}, {c, "other", round}, {c, id, "other"}} {
		if _, err = s.SubmitChecklist(ctx, bad.c, bad.claim, bad.round, []byte("done"), checklistReport(true)); err == nil {
			t.Fatal("accepted mismatched submission")
		}
	}
	if _, err = s.SubmitChecklist(ctx, c, id, round, []byte("done"), invalid); err == nil {
		t.Fatal("accepted invalid evidence")
	}
	if err = s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		entry["managed"] = value.Map{"definition": value.Map{"required": false}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SubmitChecklist(ctx, c, id, round, []byte("done"), checklistReport(true)); err == nil {
		t.Fatal("changed managed definition")
	}
}

func TestTaskChecklistSelection(t *testing.T) {
	t.Parallel()
	_, spec, c := testStore(t)
	for _, bad := range []value.Map{{"max_checks": 0}, {"max_checks": 1.5}, {"required": "false"}, {"items": []any{value.Map{"id": "scope", "text": "duplicate"}}}, {"typo": true}} {
		spec["checklist"] = bad
		if _, err := CaptureSpec(t.Context(), spec); err == nil {
			t.Fatal(bad)
		}
	}
	spec["checklist"] = value.Map{}
	spec["go_checklist"] = CompletionChecklist()
	if _, err := CaptureSpec(t.Context(), spec); err == nil {
		t.Fatal("mixed contracts")
	}
	value.Obj(c.Components["task"])["id"] = "workflow-completion:final"
	if _, err := TaskChecklist(c.Components, nil); err == nil {
		t.Fatal("implicit finalizers")
	}
	options := value.Obj(c.Components["options"])
	options["completion_plan"] = []any{}
	contract, err := TaskChecklist(c.Components, nil)
	if err != nil || len(value.List(contract["items"])) != 8 {
		t.Fatal(contract, err)
	}
	call := "dk-workflows:dk-pr-decisions"
	options["completion_plan"] = []any{value.Map{"parallel": []any{call}}}
	contract, err = TaskChecklist(c.Components, value.Map{"checklist": value.Map{"items": []any{value.Map{"id": "extra", "text": "verify extra"}}}})
	items := value.List(contract["items"])
	if err != nil || len(items) != 10 || value.Obj(items[8])["id"] != "finalizer-0-"+value.MustDigest(call)[:16] {
		t.Fatal(contract, err)
	}
}

func TestTaskChecklistInline(t *testing.T) {
	t.Parallel()
	s, c, id := taskCheckFixture(t, true, 1)
	for range 2 {
		r, err := s.Finish(t.Context(), c, id, []byte("primary"), checklistReport(true), "complete")
		if err != nil || r["checklist_complete"] != true {
			t.Fatal(r, err)
		}
	}
	d := s.Describe(c, checkEntry(t, s, c))
	if d["reusable"] != true || value.Obj(d["checklist"])["checks_used"] != 0 {
		t.Fatal(d)
	}
}

func TestTaskChecklistRetainedDefinition(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, c, id := taskCheckFixture(t, true, 3)
	r, err := s.Finish(ctx, c, id, []byte("primary"), value.Map{"complete": true}, "complete")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		entry["managed"] = value.Map{"definition": value.Map{}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.TaskContract = nil
	if replay, err := s.Start(ctx, c, StartOptions{}); err != nil || !value.Equal(replay, r) {
		t.Fatal(replay, err)
	}
	if _, err = s.SubmitChecklist(ctx, c, id, value.String(r["round"]), []byte("done"), checklistReport(true)); err != nil {
		t.Fatal(err)
	}
	before := checkEntry(t, s, c)
	if start, err := s.Start(ctx, c, StartOptions{Fresh: true}); err != nil || start["action"] != "invoke" {
		t.Fatal(start, err)
	}
	after := checkEntry(t, s, c)
	if !value.Equal(value.Obj(value.List(after["attempts"])[0])["checklist"], before["checklist"]) {
		t.Fatal("lost original checklist evidence")
	}
}
