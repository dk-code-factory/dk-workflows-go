package tasks

import (
	"os"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestBatchStatus(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, spec, c := testStore(t)
	const run = "work/~one"
	started, err := s.Start(ctx, c, StartOptions{Run: run, Cycle: "one"})
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(value.Obj(started["claim"])["id"])
	if _, err := s.FinishWithProgress(ctx, c, id, []byte("answer"), value.Map{"complete": true, "findings": []any{"found"}}, "complete", nil, "step"); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	changed := value.Merge(spec, value.Map{"task": value.Map{"instructions": "changed"}})
	missing := value.Merge(spec, value.Map{"inputs": value.Map{"bad": s.Root + "/absent"}})
	batch := value.Map{"specs": []any{spec, changed, missing}}
	if _, err := s.BatchStatus(ctx, batch, run, false, false); err == nil {
		t.Fatal("unavailable capture accepted")
	}
	batch["tolerate_missing"] = true
	for _, compact := range []bool{true, false} {
		result, err := s.BatchStatus(ctx, batch, run, compact, true)
		if err != nil {
			t.Fatal(err)
		}
		rows := value.List(result["tasks"])
		if len(rows) != 3 {
			t.Fatal(result)
		}
		first, second, third := value.Obj(rows[0]), value.Obj(rows[1]), value.Obj(rows[2])
		if first["coverage_complete"] != true || first["reusable"] != true || first["completion"] != "complete" || len(value.List(first["changed"])) != 0 {
			t.Fatal(first)
		}
		if second["reusable"] != false || second["coverage_complete"] != false || second["explanation"] == nil || !value.Equal(second["changed"], []any{"task"}) {
			t.Fatal(second)
		}
		if third["reason"] != "refresh_required" || third["diagnostic"] == nil {
			t.Fatal(third)
		}
		summary := value.Obj(value.Obj(result["runs"])[run])
		if compact {
			if first["finding_count"] != 1 || first["findings"] != nil || summary["progress"] != nil || value.Obj(summary["progress_ref"])["pointer"] != "/runs/work~1~0one/progress" {
				t.Fatal(result)
			}
		} else if len(value.List(first["findings"])) != 1 || len(value.List(summary["progress"])) != 1 {
			t.Fatal(result)
		}
	}
	batch["specs"] = []any{value.Merge(missing, value.Map{"pr": "https://github.com/owner/repo/pull/8"})}
	if _, err := s.BatchStatus(ctx, batch, run, false, false); err == nil {
		t.Fatal("wrong subject accepted")
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || string(before) != string(after) {
		t.Fatal("changed manifest", err)
	}
}
