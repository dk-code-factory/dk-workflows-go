package alternatives

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssessedPlan(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	stages := value.Map{}
	expect := func(outcome string) value.Map {
		t.Helper()
		result, err := assessedPlan(t.Context(), reviewOwner, reviewOwner, stages)
		if err != nil || result["outcome"] != outcome || result["release_reviewers"] != (outcome == "planned") || result["current_alignment_required"] != true {
			t.Fatal(result, err)
		}
		return result
	}
	add := func(stage string, report value.Map) value.Map {
		t.Helper()
		next := value.Obj(expect("review_required")["next_task"])
		if next["stage"] != stage {
			t.Fatal(next)
		}
		label := stage
		if value.Text(next["decision"]) {
			label += ":" + value.String(next["decision"])
		}
		path := filepath.Join(dir, label)
		if err := os.WriteFile(path, []byte(label), 0600); err != nil {
			t.Fatal(err)
		}
		inputs := value.Map{}
		for name, key := range value.Obj(next["dependencies"]) {
			resource, err := tasks.Resource(filepath.Join(dir, value.String(key)))
			if err != nil {
				t.Fatal(err)
			}
			inputs["assessed_"+name] = resource
		}
		report["complete"], report["evidence"] = true, []any{"review"}
		row := value.Map{"key": label, "managed": next, "components": value.Map{"inputs": inputs}, "record": value.Map{"native_handle": label, "reference": path, "report": report, "commits": value.Map{"target": "target"}}}
		stages[label] = row
		return row
	}
	add("assessment", featureAssessment())
	decision := value.Map{"id": "api", "origin": "introduced", "scope": "API", "decision": "retain interface", "questionable": true, "reason": "check compatibility", "evidence": []any{"diff"}, "rubric": "api"}
	add("inventory", value.Map{"coverage": "branch", "decisions": []any{decision}})
	comparison := legacyComparison()
	comparison["rubric"], comparison["target_revision"] = "api", "target"
	delete(comparison, "anchors")
	for i, raw := range value.List(comparison["solutions"]) {
		solution := value.Obj(raw)
		solution["ratings"], solution["rating_evidence"] = value.Map{"quality": 90 - 30*i}, value.Map{"quality": "diff"}
	}
	add("comparison", comparison)
	report := value.Map{"mode": "auto", "confident": false}
	selection := add("selection", report)
	selection["assigned"] = value.Map{"policy": value.Map{"selection": value.Map{"mode": "semi-manual", "enabled": true, "min_score_gap": 10}}}
	expect("choice_pending")
	report["confident"], report["sensitivity"], report["choice"], report["reason"], report["rejection_reasons"] = true, "stable", "pr", "API", value.Map{"smallest": "low quality"}
	interactions := add("interactions", value.Map{"compatible": true, "reason": "independent"})
	if value.Obj(value.Obj(interactions["managed"])["dependencies"])["selection_api"] != "selection:api" {
		t.Fatal(interactions)
	}
	add("alignment", value.Map{"alignment": "aligned", "reason": "checked"})
	if len(value.List(expect("planned")["governing_evidence"])) != 6 {
		t.Fatal("missing governing records")
	}
	alignment := value.Obj(value.Obj(stages["alignment"])["record"])
	alignmentReport := value.Obj(alignment["report"])
	alignmentReport["alignment"], alignmentReport["required_changes"] = "mismatch", "fix mismatch"
	value.Obj(alignment["commits"])["head"] = strings.Repeat("a", 40)
	verify := add("verification", value.Map{"disposition": "confirmed", "reason": "checked", "required_changes": "fix mismatch"})
	value.Obj(value.Obj(verify["record"])["commits"])["head"] = strings.Repeat("a", 40)
	mismatch := expect("mismatch_verified")
	allow := value.Map{"permissions": value.Map{"post_review": true}}
	if publicationPlan(mismatch, allow, false)["head"] != strings.Repeat("a", 40) {
		t.Fatal(mismatch)
	}
	for _, blocked := range []value.Map{publicationPlan(mismatch, nil, false), publicationPlan(mismatch, allow, true)} {
		if blocked["outcome"] != "publication_blocked" || blocked["release_reviewers"] != false || blocked["required_changes"] != nil || blocked["head"] != nil {
			t.Fatal(blocked)
		}
	}
	checkRejection(t, stages, true, 7)
	delete(stages, "verification")
	alignmentReport["alignment"] = "aligned"
	delete(alignmentReport, "required_changes")
	pins := value.Obj(value.Obj(selection["record"])["commits"])
	pins["target"] = "different"
	expect("recovery_required")
	pins["target"] = "target"
	report["mode"] = "manual"
	expect("recovery_required")
	path := filepath.Join(dir, "choice")
	if err := os.WriteFile(path, []byte("choose PR"), 0600); err != nil {
		t.Fatal(err)
	}
	source, err := tasks.Resource(path)
	if err != nil {
		t.Fatal(err)
	}
	value.Obj(value.Obj(selection["managed"])["definition"])["inputs"] = value.Map{"user_choice": path}
	value.Obj(value.Obj(selection["components"])["inputs"])["user_choice"] = source
	report["user_source"], report["evidence"] = path, []any{path}
	expect("planned")
	if err := os.WriteFile(path, []byte("choose smallest"), 0600); err != nil {
		t.Fatal(err)
	}
	expect("recovery_required")
	report["mode"] = "auto"
	if err := os.WriteFile(filepath.Join(dir, "selection:api"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if expect("recovery_required")["stage"] != "interactions" {
		t.Fatal("missing interactions binding")
	}
}
