package workflow

import (
	"context"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func TestIndependentCandidateChecks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var e Engine
	calls := 0
	rows := []any{}
	e = reviewerEngine(t, workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
		candidates := value.List(value.Obj(r.Inputs["review_context"])["candidates"])
		if len(candidates) != 1 || r.Role != "reviewer" {
			t.Fatal("verification was not isolated", r.ID)
		}
		calls++
		row := value.Map{"id": value.Obj(candidates[0])["id"], "status": "confirmed", "reason": "tested", "severity": "high", "references": []any{"file:4"}, "path": "file", "line": 4}
		rows = append(rows, row)
		report := value.Map{"complete": true, "evidence": []any{"test"}, "dispositions": []any{row}, "findings": []any{}}
		raw, err := value.Canonical(report)
		if err != nil {
			t.Fatal(err)
		}
		id := tasks.ID()
		native := value.Map{"taskId": id, "text": string(raw), "cost": value.Map{"status": "completed"}}
		if err = tasks.SaveNativeReceipt(ctx, e.Config.Locations, r.ID, native); err != nil {
			t.Fatal(err)
		}
		ref, err := tasks.NativeReceiptReference(ctx, e.Config.Locations, r.ID, id, raw, native)
		return Outcome{ID: r.ID, Report: report, Complete: true, NativeEvidence: ref}, err
	}))
	inputs := value.Map{"candidates": []any{value.Map{"id": "first"}, value.Map{"id": "second"}}}
	checks, err := e.checkCandidates(ctx, Request{ID: "verify", Role: "reviewer"}, inputs, nil)
	if err != nil || calls != 2 {
		t.Fatal(calls, err)
	}
	report := value.Map{"dispositions": rows}
	if err = e.confirmChecks(ctx, checks, report); err != nil {
		t.Fatal(err)
	}
	value.Obj(rows[0])["line"] = 7
	if e.confirmChecks(ctx, checks, report) == nil {
		t.Fatal("disagreed with original receipt")
	}
	report["dispositions"] = rows[1:]
	if e.confirmChecks(ctx, checks, report) == nil {
		t.Fatal("incomplete coverage")
	}
}
