package tasks

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestNextActionsProjection(t *testing.T) {
	t.Parallel()
	ctx, s, item, path := taskDefinitionFixture(t)
	d := value.Obj(item["definition"])
	value.Obj(d["resources"])["input"] = path
	d["assigned_instructions"] = "secret instructions"
	d["native_review"] = value.Map{"schema": 2, "required": false}
	options := value.Map{"reviewers": []any{[]any{"example:inspect", "example:inspect"}, "example:inspect"}}
	defs := value.Map{"reviewers/0": d, "reviewers/1": d, "reviewers/2": d}
	req := value.Map{"skill": reviewerRunner, "options": options, "definitions": defs, "cycle": "one", "run": "run"}
	get := func(after, limit int, pending ...any) value.Map {
		t.Helper()
		result, err := s.NextActions(ctx, req, pending, after, limit)
		if err != nil || result["readiness_established"] != false || strings.Contains(fmt.Sprint(result), "secret instructions") {
			t.Fatal(result, err)
		}
		return result
	}
	page := get(0, 2)
	if page["next_after"] != 2 || page["total"] != 3 {
		t.Fatal(page)
	}
	for _, row := range value.List(page["items"]) {
		if value.Obj(row)["action"] != "invoke_native" {
			t.Fatal(row)
		}
	}
	row := value.Obj(value.List(get(2, 1)["items"])[0])
	if row["action"] != "blocked_prerequisite" || row["prerequisite_count"] != 2 {
		t.Fatal(row)
	}
	if _, err := os.Stat(s.Manifest()); !os.IsNotExist(err) {
		t.Fatal("inspection admitted work", err)
	}
	req["dependencies"] = value.Map{"reviewers/0": []any{"reviewers/2"}}
	if _, err := s.NextActions(ctx, req, nil, 0, 20); err == nil {
		t.Fatal("cycle accepted")
	}
	delete(req, "dependencies")
	row = value.Obj(value.List(get(1, 1, value.Map{"action": "inspect_publication"})["items"])[0])
	if row["reason"] != "publication_recovery_required" {
		t.Fatal(row)
	}
	item = value.Merge(item, value.Map{"kind": "skill", "skill": reviewerRunner, "selection": "reviewers", "index": 0, "options": options})
	batch, err := s.PrepareTasks(ctx, value.Map{"run": "run", "cycle": "one", "tasks": []any{item}})
	if err != nil {
		t.Fatal(err)
	}
	claim := value.Obj(value.List(batch["tasks"])[0])
	before, _ := os.ReadFile(s.Manifest())
	delete(defs, "reviewers/0")
	page = get(0, 20)
	after, _ := os.ReadFile(s.Manifest())
	if string(before) != string(after) || page["selected_complete"] != false || value.Obj(value.Obj(value.List(page["items"])[0])["claim"])["pointer"] != "/entries/"+value.String(claim["key"])+"/claim" || value.Obj(value.List(page["items"])[0])["key"] != claim["key"] || value.Obj(value.List(page["items"])[1])["action"] != "reconcile_claim" {
		t.Fatal(page)
	}
}

func TestNextActionsCompletedAndDamaged(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	options := value.Map{"alternatives": value.Map{"enabled": false}, "tasks": []any{}, "finalizers": []any{value.Map{"skill": "example:inspect", "required": false}}}
	item = value.Merge(item, value.Map{"kind": "skill", "skill": fixOwner, "selection": "finalizers", "index": 0, "options": options})
	prepared, err := s.PrepareTasks(ctx, value.Map{"run": "one", "tasks": []any{item}})
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.List(prepared["tasks"])[0])
	c, err := CaptureSpec(ctx, value.Obj(row["assignment"]))
	if err != nil {
		t.Fatal(err)
	}
	report := checklistReport(true)
	report["note"] = "private report body"
	raw, _ := value.Canonical(report)
	if _, err = s.Finish(ctx, c, value.String(value.Obj(row["claim"])["id"]), raw, report, "complete"); err != nil {
		t.Fatal(err)
	}
	req := value.Map{"run": "one", "skill": fixOwner, "options": options}
	inspect := func() value.Map {
		result, err := s.NextActions(ctx, req, nil, 0, 5)
		if err != nil || strings.Contains(fmt.Sprint(result), "private report body") {
			t.Fatal(result, err)
		}
		return value.Obj(value.List(result["items"])[0])
	}
	if got := inspect(); got["action"] != "consume_result" || !value.Text(got["result"]) || value.Obj(got["assignment"])["manifest"] != s.Manifest() {
		t.Fatal(got)
	}
	saved, err := s.Result(c.Key, "original")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(value.String(saved["result"])); err != nil {
		t.Fatal(err)
	}
	if got := inspect(); got["action"] != "restore_evidence" || value.Obj(got["diagnostic"])["code"] != "evidence_missing" {
		t.Fatal(got)
	}
	if err := os.WriteFile(value.String(saved["result"]), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := inspect(); got["action"] != "restore_evidence" || value.Obj(got["diagnostic"])["code"] != "evidence_damaged" {
		t.Fatal(got)
	}
}

func TestNextActionsRetainsLimitsAndValidatesApplicability(t *testing.T) {
	t.Parallel()
	ctx, s, item, path := taskDefinitionFixture(t)
	d := value.Obj(item["definition"])
	value.Obj(d["resources"])["input"] = path
	d["native_review"] = value.Map{"schema": 2, "required": false}
	options := value.Map{"reviewers": []any{"example:inspect"}}
	req := value.Map{"run": "r", "skill": reviewerRunner, "cycle": "review", "options": options, "definitions": value.Map{"reviewers/0": d}}
	_, _, c := testStore(t)
	if err := s.transaction(ctx, func(m value.Map) error {
		return reserve(m, c, StartOptions{Run: "r", Cycle: "previous", Limits: value.Map{"review_cycles": 1}})
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := s.Read()
	inspect := func() value.Map {
		result, err := s.NextActions(ctx, req, nil, 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		return value.Obj(value.List(result["items"])[0])
	}
	if got := inspect(); got["action"] != "exhausted_allowance" || value.Obj(got["diagnostic"])["code"] != "allowance_exhausted" {
		t.Fatal(got)
	}
	req["applicability"] = value.Map{"reviewers/0": value.Map{"key": "missing", "pointer": "/claim"}}
	if got := inspect(); got["reason"] != "invalid_applicability_evidence" {
		t.Fatal(got)
	}
	after, _ := s.Read()
	if !value.Equal(before, after) {
		t.Fatal("inspection modified allowances")
	}
}

func TestNextActionsPrivateGate(t *testing.T) {
	t.Parallel()
	view := compactGate(value.Map{"outcome": "review_required", "stage": "selection", "next_task": value.Map{"decision": "api", "definition": value.Map{"instructions": "private"}, "options": value.Map{"prompt": "private"}}, "required_changes": "private"})
	if strings.Contains(fmt.Sprint(view), "private") || value.Obj(view["next_task"])["decision"] != "api" {
		t.Fatal(view)
	}
	ctx, s, _, _ := taskDefinitionFixture(t)
	p := projection{store: s, request: value.Map{"skill": reviewerRunner}}
	row := p.describe(ctx, "reviewers", 0, value.Map{"skill": "example:inspect", "agent": value.Map{"model": "model", "instructions": "private"}, "instructions": "private"})
	if strings.Contains(fmt.Sprint(row), "private") || value.Obj(value.Obj(row["invocation"])["agent"])["model"] != "model" {
		t.Fatal(row)
	}
}
