package alternatives

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func TestHardSelectionRulesCannotBeOverriddenByConfidence(t *testing.T) {
	t.Parallel()
	a := value.Map{"id": "a", "feasible": true, "total": 80.1, "material_doubts": []any{}}
	b := value.Map{"id": "b", "feasible": true, "total": 70.1, "material_doubts": []any{}}
	compared := value.Map{"solutions": []any{a, b}}
	policy := value.Map{"enabled": true, "min_score_gap": 10}
	assessment := value.Map{"mode": "auto", "confident": true, "sensitivity": "supported estimate"}
	if chosen, e := Choose(compared, policy, assessment); e != nil || chosen != "a" {
		t.Fatal(chosen, e)
	}
	b["total"] = 70.11
	if chosen, e := Choose(compared, policy, assessment); e != nil || chosen != nil {
		t.Fatal(chosen, e)
	}
	b["total"] = 60
	b["material_doubts"] = []any{"unresolved compatibility"}
	if chosen, e := Choose(compared, policy, assessment); e != nil || chosen != nil {
		t.Fatal("ignored doubts", chosen, e)
	}
	assessment = value.Map{"mode": "manual", "choice": "b", "reason": "user selected", "user_source": "request:1"}
	b["feasible"] = false
	if _, e := Choose(compared, policy, assessment); e == nil {
		t.Fatal("infeasible manual choice accepted")
	}
}
func TestRubricCannotOverrideBuiltins(t *testing.T) {
	t.Parallel()
	anchors := value.Map{}
	for _, k := range criteria {
		anchors[k] = "0 unsupported; 50 partial; 100 proven"
	}
	report := value.Map{"profile": "quality", "profile_rationale": "broad API change", "anchors": anchors}
	scoring := value.Map{"profile": "auto"}
	if _, e := Rubric(report, scoring); e != nil {
		t.Fatal(e)
	}
	report["weights"] = value.Map{"quality": 100}
	if _, e := Rubric(report, scoring); e == nil {
		t.Fatal("overridden builtins accepted")
	}
}
