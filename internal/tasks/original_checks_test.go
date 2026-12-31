package tasks

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestOriginalChecklistDoesNotGrantCurrentCoverage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, c, id := taskCheckFixture(t, true, 2)
	if _, err := s.Finish(ctx, c, id, []byte("original"), value.Map{"complete": true}, "complete"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OriginalChecks([]any{c.Key, c.Key}); err == nil {
		t.Fatal("accepted duplicate keys")
	}
	inspect := func() value.Map {
		t.Helper()
		result, err := s.OriginalChecks([]any{c.Key})
		if err != nil {
			t.Fatal(err)
		}
		return value.Obj(value.List(result["tasks"])[0])
	}
	before := checkEntry(t, s, c)
	row := inspect()
	if row["current_coverage"] != false || row["historical"] != true || row["action"] != "recheck" || !value.Equal(row["assignment"], c.Components) {
		t.Fatal(row)
	}
	submit := func(row value.Map, claim string, ok bool) (value.Map, error) {
		return s.SubmitOriginalCheck(ctx, c.Key, value.String(row["expected"]), claim, value.String(row["round"]), []byte("response"), checklistReport(ok))
	}
	if _, err := submit(row, "other", true); err == nil {
		t.Fatal("accepted unrelated claim")
	}
	next, err := submit(row, id, false)
	if err != nil || next["expected"] == row["expected"] || next["action"] != "recheck" {
		t.Fatal(next, err)
	}
	if _, err := submit(row, id, false); err == nil {
		t.Fatal("accepted stale observation")
	}
	s = &Store{s.Root, s.Subject}
	observed := inspect()
	if observed["expected"] != next["expected"] || observed["round"] != next["round"] {
		t.Fatal(observed)
	}
	done, err := submit(observed, id, true)
	if err != nil || done["action"] != "complete" || done["current_coverage"] != false {
		t.Fatal(done, err)
	}
	after := checkEntry(t, s, c)
	if !value.Equal(before["attempts"], after["attempts"]) || !value.Equal(before["result"], after["result"]) {
		t.Fatal("historical check replaced analysis")
	}
	changed := c
	changed.Components = value.Merge(c.Components, value.Map{"task": value.Map{"instructions": "changed"}})
	changed.Fingerprint = value.MustDigest(changed.Components)
	if r := s.Describe(changed, after); r["reusable"] != false || r["reason"] != "changed_inputs" {
		t.Fatal(r)
	}
}

func TestOriginalChecklistPreservesSDKObligations(t *testing.T) {
	t.Parallel()
	s, c := pendingCompletion(t)
	if _, err := s.OriginalChecks([]any{c.Key}); err == nil {
		t.Fatal("accepted managed completion as task checklist")
	}
}
