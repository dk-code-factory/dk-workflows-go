package tasks

import (
	"testing"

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
