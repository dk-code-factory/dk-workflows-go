package alternatives

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func featureAssessment() value.Map {
	return value.Map{"complete": true, "evidence": []any{"issue:1"}, "purpose": "Add API", "scope": "API", "rationale": "new behavior", "work_type": "feature", "mandatory_constraints": []any{"compatibility"}, "rubrics": []any{value.Map{"id": "api", "scope": "API", "rationale": "maintainability", "evidence": []any{"issue:1"}, "work_type": "feature", "weights": value.Map{"quality": 100}, "anchors": value.Map{"quality": value.Map{"0": "unsupported", "50": "partial", "100": "proven"}}}}}
}
func TestFeatureRubricExcludesChangeVolumeAndRequiresAnchors(t *testing.T) {
	t.Parallel()
	a := featureAssessment()
	if err := Assessment(a); err != nil {
		t.Fatal(err)
	}
	r := value.Obj(value.List(a["rubrics"])[0])
	r["weights"] = value.Map{"low_loc": 100}
	r["anchors"] = value.Map{"low_loc": value.Map{"0": "large", "50": "medium", "100": "small"}}
	if err := Assessment(a); err == nil {
		t.Fatal("feature ranked by change volume")
	}
	a = featureAssessment()
	a["work_type"] = "mixed"
	if err := Assessment(a); err == nil {
		t.Fatal("mixed work accepted without small-fix scope")
	}
	a = featureAssessment()
	delete(value.Obj(value.Obj(value.Obj(value.List(a["rubrics"])[0])["anchors"])["quality"]), "50")
	if err := Assessment(a); err == nil {
		t.Fatal("missing scoring anchor accepted")
	}
}
func TestGateRequiresIndependentVerificationAndBlocksInteractions(t *testing.T) {
	t.Parallel()
	a := featureAssessment()
	g := Gate{Target: "target", HasPR: true, Records: map[string]Record{"assessment": {a, "assessment-handle"}, "inventory": {value.Map{"complete": true, "coverage": "all branch decisions", "decisions": []any{}, "evidence": []any{"tree"}}, "inventory-handle"}}}
	step, err := g.Next()
	if err != nil || step.Stage != "interactions" {
		t.Fatal(step, err)
	}
	g.Records["interactions"] = Record{value.Map{"complete": true, "compatible": false, "reason": "incompatible", "required_changes": "resolve API boundary", "evidence": []any{"tree"}}, "interaction-handle"}
	step, err = g.Next()
	if err != nil || step.Outcome != "interactions_blocked" || step.ReleaseReviewers {
		t.Fatal(step, err)
	}
	g.Records["interactions"].Report["compatible"] = true
	g.Records["alignment"] = Record{value.Map{"complete": true, "alignment": "mismatch", "reason": "API diverges", "required_changes": "fix API", "evidence": []any{"tree"}}, "same-handle"}
	step, err = g.Next()
	if err != nil || step.Stage != "verification" {
		t.Fatal(step, err)
	}
	g.Records["verification"] = Record{value.Map{"complete": true, "disposition": "confirmed", "reason": "independently inspected", "required_changes": "fix API", "evidence": []any{"tree"}}, "same-handle"}
	if _, err = g.Next(); err == nil {
		t.Fatal("same native execution verified itself")
	}
	r := g.Records["verification"]
	r.Handle = "independent-handle"
	g.Records["verification"] = r
	step, err = g.Next()
	if err != nil || step.Outcome != "mismatch_verified" || step.ReleaseReviewers {
		t.Fatal(step, err)
	}
	g.Fix = true
	step, err = g.Next()
	if err != nil || !step.ReleaseReviewers || step.RequiredChanges != "fix API" {
		t.Fatal(step, err)
	}
}

func TestGatePreservesSettledChoicesAcrossSelectionModes(t *testing.T) {
	t.Parallel()
	for _, selectedMode := range []string{"manual", "auto"} {
		for _, currentMode := range []string{"automatic", "manual", "semi-manual"} {
			t.Run(selectedMode+"-to-"+currentMode, func(t *testing.T) {
				t.Parallel()
				a := featureAssessment()
				option := func(id, kind string, rating int) value.Map {
					m := value.Map{"id": id, "kind": kind, "production_loc": value.Map{"min": 1, "expected": 2, "max": 3, "reason": "bounded change"}, "complexity": 10, "intrusiveness": 10, "feasible": true, "recommended": true, "material_doubts": []any{}, "evidence": []any{"tree"}, "ratings": value.Map{"quality": rating}, "rating_evidence": value.Map{"quality": "verified against requirements"}}
					for _, key := range []string{"approach", "components", "pros", "cons", "handled_edges", "unhandled_edges", "complexity_reason", "intrusiveness_reason", "feasibility_reason", "recommendation_reason"} {
						m[key] = "documented " + key
					}
					return m
				}
				first, second := option("a", "pr", 90), option("b", "smallest", 70)
				selection := value.Map{"complete": true, "mode": selectedMode, "choice": "a", "reason": "meets requirements", "evidence": []any{"request:1"}, "rejection_reasons": value.Map{"b": "weaker boundary"}, "confident": true, "sensitivity": "stable against rating uncertainty", "user_source": "request:1"}
				g := Gate{Target: "target", HasPR: true, Policy: value.Map{"selection": value.Map{"mode": currentMode, "enabled": true, "min_score_gap": 10}}, UserChoices: map[string]value.Map{"d": {"choice": "a", "user_source": "request:1"}}, Records: map[string]Record{
					"assessment":   {a, "assessment"},
					"inventory":    {value.Map{"complete": true, "coverage": "all decisions", "evidence": []any{"tree"}, "decisions": []any{value.Map{"id": "d", "origin": "introduced", "scope": "API", "decision": "use a", "reason": "boundary", "questionable": true, "rubric": "api", "evidence": []any{"tree"}}}}, "inventory"},
					"comparison:d": {value.Map{"complete": true, "rubric": "api", "target_revision": "target", "alternative_coverage": "both viable approaches", "solutions": []any{first, second}, "evidence": []any{"tree"}}, "comparison"},
					"selection:d":  {selection, "selection"},
				}}
				step, err := g.Next()
				if err != nil || step.Stage != "interactions" {
					t.Fatal(step, err)
				}
				if selection["mode"] != selectedMode || value.Obj(g.Policy["selection"])["mode"] != currentMode {
					t.Fatal("mutated original selection or policy")
				}
				if selectedMode == "manual" {
					delete(g.UserChoices, "d")
					if _, err := g.Next(); err == nil {
						t.Fatal("lost original manual source requirement")
					}
					g.UserChoices = map[string]value.Map{"d": {"choice": "a", "user_source": "request:1"}}
				}
				first["feasible"] = false
				if _, err := g.Next(); err == nil {
					t.Fatal("retained infeasible choice was accepted")
				}
			})
		}
	}
}

func TestPersistedMixedRubrics(t *testing.T) {
	t.Parallel()
	report := featureAssessment()
	report["work_type"] = "mixed"
	first := value.Obj(value.List(report["rubrics"])[0])
	second := value.Merge(first, value.Map{"id": "fix", "work_type": "small_fix", "scope": "compatibility"})
	report["rubrics"] = []any{first, second}
	if got, err := AssessedRubric(report, "fix"); err != nil || got["scope"] != "compatibility" {
		t.Fatal(got, err)
	}
	if _, err := AssessedRubric(report, "unknown"); err == nil {
		t.Fatal("accepted missing scope")
	}
	for _, field := range []string{"weights", "anchors"} {
		comparison := value.Map{"target_revision": "head", "rubric": "api", field: value.Map{"other": 100}}
		if _, err := AssessedComparison(comparison, report, "api", "head", true); err == nil || err.Error() != "comparison cannot replace persisted rubric" {
			t.Fatal(field, err)
		}
	}
	second["id"] = "api"
	if _, err := AssessedRubric(report, "api"); err == nil {
		t.Fatal("duplicate rubric")
	}
}
