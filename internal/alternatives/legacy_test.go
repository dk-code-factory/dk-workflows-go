package alternatives

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func legacyComparison() value.Map {
	anchors := value.Map{}
	for _, criterion := range criteria {
		anchors[criterion] = "0 unsupported, 100 complete"
	}
	solution := func(id string, score int) value.Map {
		reasons, ratings := value.Map{}, value.Map{}
		for _, criterion := range criteria {
			ratings[criterion] = score
			reasons[criterion] = "benchmark"
		}
		item := value.Map{"id": id, "kind": id, "ratings": ratings, "rating_evidence": reasons, "feasible": true, "recommended": score > 80, "material_doubts": []any{}, "production_loc": value.Map{"min": 1, "expected": 2, "max": 3, "reason": "diff"}, "complexity": 10, "intrusiveness": 20, "evidence": []any{"diff"}}
		for _, key := range []string{"approach", "components", "pros", "cons", "handled_edges", "unhandled_edges", "complexity_reason", "intrusiveness_reason", "feasibility_reason", "recommendation_reason"} {
			item[key] = "evidence for " + id
		}
		return item
	}
	return value.Map{"profile": "quality", "profile_rationale": "API change", "anchors": anchors, "alternative_coverage": "both feasible designs", "solutions": []any{solution("pr", 90), solution("smallest", 60)}}
}

func legacyFixture(t *testing.T) (value.Map, string, func(string, value.Map) value.Map) {
	t.Helper()
	stages := value.Map{}
	dir := t.TempDir()
	add := func(stage string, report value.Map) value.Map {
		t.Helper()
		report["complete"], report["evidence"], report["reason"] = true, []any{"diff"}, "supported by diff"
		path := filepath.Join(dir, stage)
		if err := os.WriteFile(path, []byte(stage), 0600); err != nil {
			t.Fatal(err)
		}
		deps, inputs := value.Map{}, value.Map{}
		for _, name := range legacyPrerequisites[stage] {
			deps[name] = name
			capture, err := tasks.Resource(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			inputs["architecture_"+name] = capture
		}
		policy := value.Map{"scoring": value.Map{"profile": "auto"}, "auto_pick": value.Map{"enabled": true, "min_score_gap": 10}}
		assigned := value.Map{"stage": stage, "dependencies": deps, "policy": policy}
		if stage == "selection" {
			assigned["comparison_scoring"] = policy["scoring"]
		}
		entry := value.Map{"key": stage, "managed": value.Map{"dependencies": value.Clone(deps)}, "components": value.Map{"inputs": inputs, "options": value.Map{"architecture": assigned}}, "record": value.Map{"report": report, "reference": path, "native_handle": stage}}
		stages[stage] = entry
		return entry
	}
	return stages, dir, add
}

func TestLegacyPlan(t *testing.T) {
	t.Parallel()
	stages, dir, add := legacyFixture(t)
	expect := func(consumer, outcome string) value.Map {
		t.Helper()
		got, err := legacyPlan(t.Context(), reviewOwner, consumer, stages)
		if err != nil || got["outcome"] != outcome || got["current_alignment_required"] != true || got["release_reviewers"] != (outcome == "planned" || outcome == "skipped") {
			t.Fatal(got, err)
		}
		return got
	}
	assessment := value.Map{"required": false}
	first := add("assessment", assessment)
	expect(reviewOwner, "skipped")
	first["problem"] = "lost receipt"
	expect(reviewOwner, "recovery_required")
	delete(first, "problem")
	assessment["required"] = true
	if expect(reviewOwner, "review_required")["stage"] != "comparison" {
		t.Fatal("wrong stage")
	}
	add("comparison", legacyComparison())
	selection := value.Map{"mode": "auto"}
	selected := add("selection", selection)
	expect(reviewOwner, "choice_pending")
	selection["confident"], selection["sensitivity"], selection["choice"], selection["rejection_reasons"] = true, "stable", "smallest", value.Map{"smallest": "lower score"}
	expect(reviewOwner, "recovery_required")
	selection["choice"] = "pr"
	expect(reviewOwner, "review_required")
	choice := filepath.Join(dir, "choice")
	if err := os.WriteFile(choice, []byte("choose pr"), 0600); err != nil {
		t.Fatal(err)
	}
	selection["mode"], selection["user_source"] = "manual", choice
	expect(reviewOwner, "recovery_required")
	value.Obj(selected["managed"])["definition"] = value.Map{"inputs": value.Map{"user_choice": choice}}
	source, err := tasks.Resource(choice)
	if err != nil {
		t.Fatal(err)
	}
	value.Obj(value.Obj(selected["components"])["inputs"])["user_choice"] = source
	expect(reviewOwner, "recovery_required")
	selection["evidence"] = []any{choice}
	expect(reviewOwner, "review_required")
	if err := os.WriteFile(choice, []byte("choose smallest"), 0600); err != nil {
		t.Fatal(err)
	}
	expect(reviewOwner, "recovery_required")
	if err := os.WriteFile(choice, []byte("choose pr"), 0600); err != nil {
		t.Fatal(err)
	}
	align := value.Map{"alignment": "aligned"}
	add("alignment", align)
	expect(reviewOwner, "planned")
	align["alignment"] = "uncertain"
	expect(reviewOwner, "alignment_blocked")
	align["alignment"], align["required_changes"] = "mismatch", "fix mismatch"
	if len(value.List(expect(fixOwner, "planned")["governing_evidence"])) != 4 {
		t.Fatal("missing fix evidence")
	}
	if expect(reviewOwner, "review_required")["stage"] != "verification" {
		t.Fatal("missing verification")
	}
	verify := add("verification", value.Map{"disposition": "confirmed", "required_changes": "fix mismatch"})
	expect(reviewOwner, "mismatch_verified")
	value.Obj(verify["record"])["native_handle"] = "alignment"
	expect(reviewOwner, "recovery_required")
	value.Obj(verify["record"])["native_handle"] = "verification"
	deps := value.Obj(value.Obj(selected["managed"])["dependencies"])
	deps["comparison"] = "other"
	expect(reviewOwner, "recovery_required")
	deps["comparison"] = "comparison"
	if err := os.WriteFile(filepath.Join(dir, "comparison"), []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if expect(reviewOwner, "recovery_required")["stage"] != "selection" {
		t.Fatal("lost comparison binding")
	}
}
