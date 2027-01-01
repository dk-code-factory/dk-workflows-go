package tasks

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestInvocationPreflight(t *testing.T) {
	t.Parallel()
	const skill = "example:code-review"
	call := value.Map{"skill": skill, "agent": value.Map{"model": "native", "reasoning_effort": "high"}}
	first, second := "plan/reviewers/0/0", "plan/reviewers/1/0"
	calls := []any{value.Map{"location": first, "invocation": call}, value.Map{"location": second, "invocation": call}}
	transport := value.Map{"availability": "available", "invocation_results": true}
	capabilities := value.Map{"delegation": true, "models": value.Map{"native": []any{"high"}}, "native_evidence": transport}
	contracts := value.Map{first: value.Map{"schema": 2, "required": false}}
	in := value.Map{"calls": calls, "available": []any{}, "capabilities": capabilities, "native_reviews": contracts}
	check := func(ready bool, agents int, gaps []string) {
		t.Helper()
		out, err := InvocationPreflight(in)
		rows := value.List(out["unsupported_native_reviews"])
		if err != nil || out["ready"] != ready || len(value.List(out["unsupported_agents"])) != agents || ready != (out["diagnostics"] == nil) {
			t.Fatal(out, err)
		}
		if len(gaps) == 0 {
			if len(rows) != 0 {
				t.Fatal(out)
			}
			return
		}
		if len(rows) != 1 || value.Obj(rows[0])["location"] != second || !value.Equal(value.Obj(rows[0])["missing"], gaps) {
			t.Fatal(out)
		}
	}
	check(false, 0, []string{"resolved native review requirements"})
	out, _ := InvocationPreflight(in)
	if !value.Equal(out["missing_selected_skills"], []string{skill}) || value.Obj(value.List(out["diagnostics"])[0])["code"] != "execution_contract_missing" {
		t.Fatal(out)
	}
	in["available"] = []any{skill, skill}
	contracts[second] = value.Map{"schema": 1, "skill_version": "v1", "passes": []any{value.Map{"role": "review", "drivers": []any{[]any{"go", "test"}}}}}
	check(false, 0, []string{"child_results"})
	transport["child_results"] = true
	check(true, 0, nil)
	transport["tool_observations"] = true
	check(false, 0, []string{"inventory_complete"})
	transport["inventory_complete"] = true
	check(true, 0, nil)
	capabilities["models"] = value.Map{"native": []any{"low"}}
	check(false, 2, nil)
	capabilities["delegation"] = false
	check(false, 2, []string{"native delegation"})
	for _, patch := range []value.Map{
		{"available": []any{1}}, {"calls": []any{calls[0], calls[0]}}, {"unknown": false},
		{"native_reviews": value.Map{"absent": contracts[first]}}, {"native_reviews": value.Map{first: nil}},
		{"capabilities": value.Map{"models": value.Map{"native": []any{"invalid"}}}},
		{"capabilities": value.Map{"native_evidence": value.Map{"child_results": 1}}},
		{"capabilities": value.Map{"delegation": "yes"}},
	} {
		if report, err := InvocationPreflight(value.Merge(in, patch)); err == nil {
			t.Fatal(patch, report)
		}
	}
}

func TestSkillCalls(t *testing.T) {
	t.Parallel()
	ctx, s, _, _ := taskDefinitionFixture(t)
	loader := ctx.Value(taskPolicyKey{}).(taskPolicy).loader
	repo := value.String(s.Subject["repository"])
	call := func(name, stage string, options value.Map, parent any) map[string]value.Map {
		t.Helper()
		rows, err := SkillCalls(loader, repo, "", name, stage, options, parent)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := InvocationPreflight(value.Map{"calls": rows, "available": []any{}}); err != nil {
			t.Fatal(err)
		}
		result := map[string]value.Map{}
		for _, raw := range rows {
			m := value.Obj(raw)
			result[value.String(m["location"])] = value.Obj(m["invocation"])
		}
		return result
	}
	runner := value.Map{"skill": reviewerRunner, "options": value.Map{"reviewers": []any{[]any{"example:a", "example:b"}}}}
	opts := value.Map{"tasks": []any{runner}, "finalizers": []any{"example:final"}, "alternatives": value.Map{"review_skill": "example:compare"}}
	rev := call(reviewOwner, "review", opts, nil)
	prefix := reviewOwner + "/tasks/0/0/reviewers/"
	if len(rev) != 5 || rev[prefix+"0/1"]["skill"] != "example:b" || rev[prefix+"1/0"]["skill"] != "dk-workflows:dk-code-simplify" {
		t.Fatal(rev)
	}
	alt := call(reviewOwner, "alternatives", opts, nil)
	if len(alt) != 3 || alt[reviewOwner+"/assessed-alternatives"]["skill"] != "dk-workflows:dk-pr-alternatives" {
		t.Fatal(alt)
	}
	finals := call(reviewOwner, "finalizers", opts, nil)
	if len(finals) != 2 || finals[reviewOwner+"/finalizers/0/0"]["skill"] != "example:final" {
		t.Fatal(finals)
	}
	bound := call(reviewerRunner, "", nil, value.Map{"skill": reviewOwner, "options": opts, "index": 0})
	if len(bound) != 4 || !value.Text(bound[reviewerRunner]["instructions"]) {
		t.Fatal(bound)
	}
	const iter = "dk-workflows:dk-pr-iter"
	both := call(iter, "", nil, nil)
	if both[iter+"/routes/own_pr"]["skill"] != fixOwner || both[iter+"/routes/other_pr"]["skill"] != reviewOwner {
		t.Fatal(both)
	}
	if _, err := SkillCalls(loader, repo, "", fixOwner, "bad", nil, nil); err == nil {
		t.Fatal("invalid stage")
	}
}

func TestSkillCallRecursion(t *testing.T) {
	t.Parallel()
	ctx, s, _, _ := taskDefinitionFixture(t)
	loader := ctx.Value(taskPolicyKey{}).(taskPolicy).loader
	repo := value.String(s.Subject["repository"])
	opts := value.Map{"alternatives": value.Map{"enabled": false}, "tasks": []any{value.Map{"parallel": []any{value.Map{"skill": "team:check", "required": false}, value.Map{"instructions": "Read scope."}}}}, "finalizers": []any{}}
	calls, err := SkillCalls(loader, repo, "", fixOwner, "", opts, nil)
	if err != nil {
		t.Fatal(err)
	}
	report, err := InvocationPreflight(value.Map{"calls": calls, "available": []any{fixOwner}})
	if err != nil || !value.Equal(report["missing_selected_skills"], []any{"team:check"}) {
		t.Fatal(report, err)
	}
	path, err := loader.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, value.Map{"skill_defaults": value.Map{fixOwner: value.Map{"options": value.Map{"tasks": []any{value.Map{"skill": fixOwner}}}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := SkillCalls(loader, repo, "", fixOwner, "", nil, nil); err == nil || !strings.Contains(err.Error(), "recursive") {
		t.Fatal(err)
	}
}

func TestProcessCalls(t *testing.T) {
	t.Parallel()
	ctx, s, _, _ := taskDefinitionFixture(t)
	loader := ctx.Value(taskPolicyKey{}).(taskPolicy).loader
	result, err := loader.WorkflowSettings(value.String(s.Subject["repository"]), "", true)
	if err != nil {
		t.Fatal(err)
	}
	settings := value.Obj(result["settings"])
	row := value.Map{"coordinator": "example:main", "tasks": value.Map{"inspect": "example:inspect"}, "finalizers": []any{[]any{"example:a", "example:b"}}, "hooks": value.Map{"before_cycle": []any{"example:before"}, "after_cycle": []any{"example:after"}}}
	value.Obj(settings["processes"])["custom"] = row
	defaults := value.Obj(settings["skill_defaults"])
	defaults["example:inspect"] = value.Map{"options": value.Map{"reviewers": []any{"example:review"}}}
	calls, err := ProcessCalls(settings, "custom")
	if err != nil || len(calls) != 7 {
		t.Fatal(calls, err)
	}
	for i, want := range []string{"coordinator", "tasks/inspect", "tasks/inspect/options/reviewers/0", "finalizers/0/0", "finalizers/0/1", "hooks/before_cycle/0", "hooks/after_cycle/0"} {
		if value.Obj(calls[i])["location"] != "/processes/custom/"+want {
			t.Fatal(calls[i])
		}
	}
	if _, err := ProcessCalls(settings, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := ProcessCalls(settings, "missing"); err == nil {
		t.Fatal("missing process")
	}
	defaults["example:review"] = defaults["example:inspect"]
	if _, err := ProcessCalls(settings, "custom"); err == nil {
		t.Fatal("recursive reviewer")
	}
}
