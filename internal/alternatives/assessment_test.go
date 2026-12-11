package alternatives

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func featureAssessment() value.Map {
	return value.Map{"complete": true, "evidence": []any{"issue:1"}, "purpose": "Add API", "scope": "API", "rationale": "new behavior", "work_type": "feature", "mandatory_constraints": []any{"compatibility"}, "rubrics": []any{value.Map{"id": "api", "scope": "API", "rationale": "maintainability", "evidence": []any{"issue:1"}, "work_type": "feature", "weights": value.Map{"quality": 100}, "anchors": value.Map{"quality": value.Map{"0": "unsupported", "50": "partial", "100": "proven"}}}}}
}
func TestFeatureRubricExcludesChangeVolumeAndRequiresAnchors(t *testing.T) {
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
