package alternatives

import (
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Assessment implements the purpose-sensitive rubric contract introduced in
// upstream pr_assessment.py. Features may not be ranked by change volume.
func Assessment(report value.Map) error {
	if err := Evidence(report); err != nil {
		return err
	}
	for _, key := range []string{"purpose", "scope", "rationale"} {
		if !text(report[key]) {
			return fmt.Errorf("assessment requires %s", key)
		}
	}
	kind := value.String(report["work_type"])
	if kind != "small_fix" && kind != "feature" && kind != "mixed" {
		return errors.New("assessment requires small_fix, feature or mixed")
	}
	constraints, ok := report["mandatory_constraints"].([]any)
	if !ok {
		return errors.New("assessment requires explicit mandatory constraints")
	}
	for _, item := range constraints {
		if !text(item) {
			return errors.New("invalid mandatory constraint")
		}
	}
	rubrics := value.List(report["rubrics"])
	if len(rubrics) == 0 {
		return errors.New("assessment requires scoped rubrics")
	}
	seen, types := map[string]bool{}, map[string]bool{}
	for _, raw := range rubrics {
		r := value.Obj(raw)
		id := value.String(r["id"])
		if !text(id) || seen[id] {
			return errors.New("rubrics require distinct nonempty IDs")
		}
		seen[id] = true
		for _, key := range []string{"scope", "rationale"} {
			if !text(r[key]) {
				return fmt.Errorf("rubric requires %s", key)
			}
		}
		if err := Evidence(r); err != nil {
			return err
		}
		rkind := value.String(r["work_type"])
		if rkind != "small_fix" && rkind != "feature" || kind != "mixed" && rkind != kind {
			return errors.New("rubric type differs from assessment scope")
		}
		types[rkind] = true
		weights, anchors := value.Obj(r["weights"]), value.Obj(r["anchors"])
		if len(weights) == 0 || len(anchors) != len(weights) {
			return errors.New("each criterion requires weights and anchors")
		}
		sum := 0
		for criterion, rawWeight := range weights {
			n, valid := integer(rawWeight)
			if !text(criterion) || !valid || n <= 0 || n > 100 {
				return errors.New("positive integer weights totaling 100 required")
			}
			sum += n
			if rkind == "feature" && (criterion == "low_loc" || criterion == "low_intrusiveness" || criterion == "change_volume") {
				return errors.New("feature ranking excludes change volume")
			}
			a := value.Obj(anchors[criterion])
			if len(a) != 3 || !text(a["0"]) || !text(a["50"]) || !text(a["100"]) {
				return errors.New("each criterion needs explicit 0/50/100 anchors")
			}
		}
		if sum != 100 {
			return errors.New("rubric weights must sum to 100")
		}
	}
	if kind == "mixed" && (!types["feature"] || !types["small_fix"]) {
		return errors.New("mixed work needs rubrics for both scopes")
	}
	return nil
}

func AssessedRubric(report value.Map, id string) (value.Map, error) {
	if err := Assessment(report); err != nil {
		return nil, err
	}
	for _, raw := range value.List(report["rubrics"]) {
		if r := value.Obj(raw); r["id"] == id {
			return r, nil
		}
	}
	return nil, errors.New("decision requires an applicable persisted rubric")
}

// AssessedComparison binds every rating to the same original rubric and target
// revision, then computes totals using the common Go arithmetic.
func AssessedComparison(report, assessment value.Map, rubricID, target string, hasPR bool) (value.Map, error) {
	r, err := AssessedRubric(assessment, rubricID)
	if err != nil {
		return nil, err
	}
	if !text(target) || report["rubric"] != rubricID || report["target_revision"] != target {
		return nil, errors.New("comparison must bind its persisted rubric and target revision")
	}
	for _, field := range []string{"weights", "anchors"} {
		if raw, exists := report[field]; exists && !value.Equal(raw, r[field]) {
			return nil, errors.New("comparison cannot replace persisted rubric")
		}
	}
	anchors := value.Map{}
	for key, anchor := range value.Obj(r["anchors"]) {
		b, e := value.Canonical(anchor)
		if e != nil {
			return nil, e
		}
		anchors[key] = string(b)
	}
	normalized := value.Merge(report, value.Map{"profile": "custom", "profile_rationale": r["rationale"], "weights": r["weights"], "anchors": anchors})
	return Comparison(normalized, value.Map{"profile": "custom", "custom_prompt": "Use persisted assessment rubric"}, hasPR)
}

func AssessedSelection(compared, policy, report value.Map) (any, error) {
	mode := value.String(policy["mode"])
	if mode != "automatic" && mode != "manual" && mode != "semi-manual" {
		return nil, errors.New("invalid alternatives selection mode")
	}
	if mode == "automatic" && report["mode"] == "manual" {
		return nil, errors.New("automatic selection cannot consume a manual choice")
	}
	if mode == "manual" && report["mode"] != "manual" {
		if report["mode"] != "auto" || report["choice"] != nil {
			return nil, errors.New("manual mode requires an explicit sourced choice")
		}
		return nil, nil
	}
	return Choose(compared, policy, report)
}

func Inventory(report, assessment value.Map) error {
	if err := Assessment(assessment); err != nil {
		return err
	}
	if err := Evidence(report); err != nil {
		return err
	}
	if !text(report["coverage"]) {
		return errors.New("inventory requires branch-wide coverage")
	}
	decisions, ok := report["decisions"].([]any)
	if !ok {
		return errors.New("inventory requires explicit decisions")
	}
	seen := map[string]bool{}
	for _, raw := range decisions {
		d := value.Obj(raw)
		id := value.String(d["id"])
		if !text(id) || seen[id] {
			return errors.New("decision IDs must be distinct")
		}
		seen[id] = true
		if d["origin"] != "inherited" && d["origin"] != "introduced" && d["origin"] != "materially_changed" {
			return errors.New("decision requires explicit origin")
		}
		for _, key := range []string{"scope", "decision", "reason"} {
			if !text(d[key]) {
				return fmt.Errorf("decision requires %s", key)
			}
		}
		if _, ok := d["questionable"].(bool); !ok {
			return errors.New("judge each decision questionable or retained")
		}
		if err := Evidence(d); err != nil {
			return err
		}
		if _, err := AssessedRubric(assessment, value.String(d["rubric"])); err != nil {
			return err
		}
	}
	return nil
}
