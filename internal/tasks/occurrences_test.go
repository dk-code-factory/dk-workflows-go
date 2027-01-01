package tasks

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestTaskOccurrenceRecovery(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"hook", "finalizer"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx, s, item, _ := taskDefinitionFixture(t)
			loader := ctx.Value(taskPolicyKey{}).(taskPolicy).loader
			path, err := loader.ScopePath(value.String(s.Subject["repository"]))
			if err != nil {
				t.Fatal(err)
			}
			d := value.Obj(item["definition"])
			delete(d, "responsibility")
			item["kind"] = kind
			if kind == "hook" {
				delete(d, "assigned_instructions")
				d["skill_identity"] = "dk-workflows:dk-pr-fix"
				item["phase"], item["index"] = "before_cycle", 0
			} else {
				item["finalizer"] = "example:inspect"
			}
			settings := value.Map{"processes": value.Map{"pr-fix": value.Map{"hooks": value.Map{"before_cycle": []any{value.Map{"instructions": "Check scope."}}}, "finalizers": []any{"example:inspect"}}}}
			if err = storage.Write(path, settings); err != nil {
				t.Fatal(err)
			}
			req := value.Map{"run": "run", "cycle": "one", "tasks": []any{item}}
			prepare := func() value.Map {
				t.Helper()
				result, err := s.PrepareTasks(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				return value.Obj(value.List(result["tasks"])[0])
			}
			row := prepare()
			c, err := CaptureSpec(ctx, value.Obj(row["assignment"]))
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(value.Obj(row["claim"])["id"])
			if _, err = s.Finish(ctx, c, id, []byte("ok"), checklistReport(true), "complete"); err != nil {
				t.Fatal(err)
			}
			s = &Store{s.Root, s.Subject}
			if replay := prepare(); replay["action"] != "reuse" {
				t.Fatal(replay)
			}
			status, err := s.ResumeTasks(ctx, nil, "run", false)
			if err != nil || value.Obj(value.List(status["tasks"])[0])["reusable"] != true || len(value.List(value.Obj(value.Obj(status["runs"])["run"])["cycles"])) != 0 {
				t.Fatal(status, err)
			}
			req["run"] = "other"
			other := prepare()
			filtered, err := s.ResumeTasks(ctx, nil, "run", false)
			if err != nil || len(value.List(filtered["tasks"])) != 1 || value.Obj(value.List(filtered["tasks"])[0])["key"] != row["key"] || other["key"] == row["key"] {
				t.Fatal(filtered, err)
			}
			if err = storage.Write(path, value.Map{"processes": value.Map{"pr-fix": value.Map{"hooks": value.Map{"before_cycle": []any{}}, "finalizers": []any{}}}}); err != nil {
				t.Fatal(err)
			}
			status, err = s.ResumeTasks(ctx, nil, "run", false)
			if err != nil || value.Obj(value.List(status["tasks"])[0])["reason"] != "refresh_required" {
				t.Fatal(status, err)
			}
		})
	}
}

func TestTaskCompletionRetainsEmptyFinalizers(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	item["kind"] = "completion"
	item["options"] = value.Map{"alternatives": value.Map{"enabled": false}, "finalizers": []any{}}
	d := value.Obj(item["definition"])
	d["skill_identity"] = "dk-workflows:dk-pr-fix"
	request := value.Map{"tasks": []any{item}, "run": "r", "cycle": "c"}
	prepared, err := s.PrepareTasks(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.List(prepared["tasks"])[0])
	spec := value.Obj(row["assignment"])
	if spec["cacheable"] != false || !value.Equal(value.Obj(spec["options"])["completion_plan"], []any{}) || len(value.List(value.Obj(row["checklist"])["items"])) != 8 {
		t.Fatal(row)
	}
	if _, err = s.PrepareTasks(ctx, value.Merge(request, value.Map{"ci_repair": true})); err == nil {
		t.Fatal("completion charged CI budget")
	}
}
func TestTaskRepeatedReviewerClaims(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	item["kind"], item["skill"], item["selection"], item["index"] = "skill", "dk-workflows:dk-pr-reviewers-run", "reviewers", 0
	item["options"] = value.Map{"reviewers": []any{"example:inspect", "example:inspect"}}
	d := value.Obj(item["definition"])
	d["native_review"] = value.Map{"schema": 2, "required": false}
	second := value.Merge(item, value.Map{"index": 1})
	req := value.Map{"tasks": []any{item, second}, "run": "run", "cycle": "one"}
	batch, err := s.PrepareTasks(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	rows := value.List(batch["tasks"])
	if len(rows) != 2 || value.Obj(rows[0])["key"] == value.Obj(rows[1])["key"] {
		t.Fatal(rows)
	}
	replay, err := s.PrepareTasks(ctx, req)
	if err != nil || !value.Equal(replay["unfinished"], batch["unfinished"]) {
		t.Fatal(err)
	}
}

func TestTaskSkillOccurrenceDefaultsAndBudget(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	item["kind"], item["skill"], item["selection"], item["index"] = "skill", "dk-workflows:dk-pr-fix", "finalizers", 0
	item["options"] = value.Map{"alternatives": value.Map{"enabled": false}, "finalizers": []any{value.Map{"skill": "example:inspect", "required": false}}}
	req := value.Map{"run": "r", "cycle": "ignored", "tasks": []any{item}}
	batch, err := s.PrepareTasks(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.List(batch["tasks"])[0])
	if value.Obj(row["checklist"])["required"] != false {
		t.Fatal("lost optional status")
	}
	c, err := CaptureSpec(ctx, value.Obj(row["assignment"]))
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(value.Obj(row["claim"])["id"])
	for _, bad := range []StartOptions{{Run: "other", Recover: id}, {Run: "r", Recover: id, Cycle: "cycle"}, {Run: "r", Recover: id, CIRepair: true}} {
		if _, err = s.Start(ctx, c, bad); err == nil {
			t.Fatal("changed retained budget", bad)
		}
	}
	if _, err = s.Finish(ctx, c, id, []byte("done"), checklistReport(true), "complete"); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status("r")
	if err != nil || len(value.List(value.Obj(value.Obj(status["runs"])["r"])["cycles"])) != 0 {
		t.Fatal(status, err)
	}
}

func TestTaskInterruptedHookReconciliation(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	path, err := ctx.Value(taskPolicyKey{}).(taskPolicy).loader.ScopePath(value.String(s.Subject["repository"]))
	if err != nil {
		t.Fatal(err)
	}
	item["kind"], item["phase"], item["index"] = "hook", "before_cycle", 0
	req := value.Map{"tasks": []any{item}, "run": "run", "cycle": "one"}
	write := func(text string) []any {
		t.Helper()
		hooks := []any{value.Map{"skill": "example:inspect", "instructions": text}}
		if err := storage.Write(path, value.Map{"processes": value.Map{"pr-fix": value.Map{"hooks": value.Map{"before_cycle": hooks}}}}); err != nil {
			t.Fatal(err)
		}
		return hooks
	}
	write("first")
	prepared, err := s.PrepareTasks(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.List(prepared["tasks"])[0])
	claim := value.Obj(row["claim"])
	phase := value.Obj(value.Obj(value.Obj(row["assignment"])["options"])["hook_phase"])
	next := value.Merge(phase, value.Map{"hooks": write("updated")})
	if _, err = s.PrepareTasks(ctx, req); err == nil {
		t.Fatal("accepted changed phase")
	}
	if err = s.Invalidate(ctx, []string{value.String(row["key"])}, "stopped and reconciled", value.String(claim["id"])); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileHooks(ctx, next, value.MustDigest(phase), "inspected effects"); err != nil {
		t.Fatal(err)
	}
	batch, err := s.PrepareTasks(ctx, req)
	if err != nil || value.Obj(value.List(batch["tasks"])[0])["action"] != "invoke" {
		t.Fatal(batch, err)
	}
}
