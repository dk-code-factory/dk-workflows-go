package alternatives

import (
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestImpactPlan(t *testing.T) {
	t.Parallel()
	stages, dir, add := legacyFixture(t)
	live := github.Pull{Head: "head", BaseTip: "target", Body: "reviewed body"}
	pins := value.Map{"head": "head", "target": "target", "base": "base"}
	metadata := filepath.Join(dir, "pr.json")
	if err := storage.Write(metadata, value.Map{"body": live.Body, "headRefOid": live.Head}); err != nil {
		t.Fatal(err)
	}
	policy := value.Map{"review_skill": "dk-workflows:dk-pr-alternatives", "scoring": value.Map{"profile": "auto", "profile_selection_prompt": "rate"}, "auto_pick": value.Map{"enabled": true, "min_score_gap": 10}}
	capture := func(path string) value.Map {
		t.Helper()
		r, err := tasks.Resource(path)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	bind := func(entry value.Map, stage string) {
		value.Obj(legacyAssignment(entry)["dependencies"])[stage] = stage
		value.Obj(value.Obj(entry["managed"])["dependencies"])[stage] = stage
		value.Obj(value.Obj(entry["components"])["inputs"])["alternatives_"+stage] = capture(filepath.Join(dir, stage))
	}
	current := func(entry value.Map) {
		value.Obj(entry["record"])["commits"] = value.Clone(pins)
		value.Obj(entry["managed"])["definition"] = value.Map{"inputs": value.Map{"alternatives_current_pr": metadata}}
		value.Obj(value.Obj(entry["components"])["inputs"])["alternatives_current_pr"] = capture(metadata)
	}
	expect := func(outcome string) {
		t.Helper()
		result, err := impactPlan(t.Context(), stages, policy, live)
		if err != nil || result["outcome"] != outcome || result["release_reviewers"] != (outcome == "aligned" || outcome == "skipped") {
			t.Fatal(result, err)
		}
	}
	assessment := value.Map{"required": false}
	first := add("assessment", assessment)
	skill := value.Map{"identity": "dk-workflows:dk-architecture-review"}
	value.Obj(first["components"])["skill"] = skill
	expect("impact_required")
	report := value.Map{"impact": "material"}
	impact := add("impact", report)
	current(impact)
	bind(impact, "assessment")
	expect("analysis_required")
	report["impact"] = "uncertain"
	expect("analysis_required")
	report["impact"] = "nonmaterial"
	expect("skipped")
	assessment["required"] = true
	comparison := add("comparison", legacyComparison())
	value.Obj(comparison["components"])["skill"] = skill
	value.Obj(legacyAssignment(comparison)["policy"])["scoring"] = value.Clone(policy["scoring"])
	selection := add("selection", value.Map{"mode": "auto", "choice": "pr", "confident": true, "sensitivity": "stable", "rejection_reasons": value.Map{"smallest": "score"}})
	legacyAssignment(selection)["comparison_scoring"] = policy["scoring"]
	bind(impact, "comparison")
	bind(impact, "selection")
	impact["selection_reference"] = filepath.Join(dir, "selection")
	alignment := value.Map{"alignment": "aligned"}
	aligned := add("alignment", alignment)
	current(aligned)
	bind(aligned, "impact")
	expect("aligned")
	live.Body = "changed"
	expect("impact_required")
	live.Body = "reviewed body"
	live.Head = "new"
	expect("impact_required")
	live.Head = "head"
	live.BaseTip = "changed"
	expect("impact_required")
	live.BaseTip = "target"
	value.Obj(policy["scoring"])["profile_selection_prompt"] = "changed"
	expect("analysis_required")
	value.Obj(policy["scoring"])["profile_selection_prompt"] = "rate"
	value.Obj(policy["auto_pick"])["enabled"] = false
	expect("analysis_required")
	value.Obj(policy["auto_pick"])["enabled"] = true
	value.Obj(selection["record"])["reference"] = filepath.Join(dir, "replacement")
	expect("impact_required")
	bind(selection, "impact")
	expect("recovery_required")
	if err := storage.Atomic(filepath.Join(dir, "replacement"), []byte("new result")); err != nil {
		t.Fatal(err)
	}
	value.Obj(value.Obj(aligned["components"])["inputs"])["architecture_selection"] = capture(filepath.Join(dir, "replacement"))
	expect("aligned")
	alignment["alignment"], alignment["required_changes"] = "mismatch", "change approach"
	expect("review_required")
	verification := add("verification", value.Map{"disposition": "confirmed", "required_changes": "change approach"})
	current(verification)
	expect("publication_blocked")
	value.Obj(value.Obj(verification["record"])["commits"])["base"] = "different"
	expect("impact_required")
}
