package alternatives

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestIncomingGate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	stages, dir, add := legacyFixture(t)
	assessment := add("assessment", value.Map{"required": true})
	comparison := add("comparison", legacyComparison())
	policy := value.Map{"review_skill": "dk-workflows:dk-pr-alternatives", "scoring": value.Map{"profile": "quality"}, "auto_pick": value.Map{"enabled": true, "min_score_gap": 10}}
	for _, entry := range []value.Map{assessment, comparison} {
		value.Obj(entry["components"])["skill"] = value.Map{"identity": "dk-workflows:dk-alternatives-review"}
	}
	value.Obj(legacyAssignment(comparison)["policy"])["scoring"] = policy["scoring"]
	selection := add("selection", value.Map{"mode": "auto", "choice": "pr", "confident": true, "sensitivity": "stable", "rejection_reasons": value.Map{"smallest": "quality"}})
	legacyAssignment(selection)["comparison_scoring"] = policy["scoring"]
	report := value.Map{"alignment": "aligned"}
	alignment := add("alignment", report)
	pins := value.Map{"head": "head", "base": "base", "target": "target"}
	for _, row := range []value.Map{assessment, alignment} {
		value.Obj(row["record"])["commits"] = value.Clone(pins)
	}
	refs := value.Map{"assessment": "assessment", "comparison": "comparison", "selection": "selection", "alignment": "alignment"}
	options := value.Map{"alternatives": policy}
	const pr = "https://github.com/o/r/pull/1"
	liveBody := "initial"
	reads := 0
	api := rejectionReader(func(path string) (any, error) {
		reads++
		switch path {
		case "repos/o/r/pulls/1":
			return value.Map{"number": 1, "html_url": pr, "body": liveBody, "user": value.Map{"id": 9}, "head": value.Map{"sha": "head"}, "base": value.Map{"sha": "base", "ref": "main", "repo": value.Map{"full_name": "o/r"}}}, nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": "target"}}, nil
		}
		return nil, fmt.Errorf("unexpected %s", path)
	})
	check := func(keys value.Map, want string) {
		t.Helper()
		plan, err := incomingGate(ctx, value.Map{"repository": "github.com/o/r", "pr": pr}, stages, options, keys, true, publication.Journal{}, api)
		if want == "" {
			if err == nil {
				t.Fatal("unexpected acceptance", keys, plan)
			}
			return
		}
		if err != nil || plan["outcome"] != want || plan["release_reviewers"] != (want == "aligned") {
			t.Fatal(plan, err)
		}
	}
	check(refs, "aligned")
	if reads != 0 {
		t.Fatal("unexpected historical PR read")
	}
	for key := range refs {
		wrong := value.Merge(refs, value.Map{key: "other"})
		check(wrong, "")
		delete(wrong, key)
		check(wrong, "")
	}
	value.Obj(policy["auto_pick"])["enabled"] = false
	check(refs, "")
	value.Obj(policy["auto_pick"])["enabled"] = true
	value.Obj(value.Obj(assessment["record"])["commits"])["head"] = "other"
	check(refs, "")
	value.Obj(assessment["record"])["commits"] = pins
	refs["manual"] = true
	check(refs, "")
	bind := func(row value.Map, name string, metadata value.Map) {
		path := filepath.Join(dir, name)
		if err := storage.Write(path, metadata); err != nil {
			t.Fatal(err)
		}
		source, err := tasks.Resource(path)
		if err != nil {
			t.Fatal(err)
		}
		value.Obj(row["managed"])["definition"] = value.Map{"inputs": value.Map{name: path}}
		value.Obj(value.Obj(row["components"])["inputs"])[name] = source
	}
	bind(assessment, "architecture_request", value.Map{"id": "id", "source": "user", "instruction": "review"})
	bind(alignment, "alternatives_current_pr", value.Map{"body": liveBody, "headRefOid": "head"})
	check(refs, "aligned")
	liveBody = "changed"
	check(refs, "impact_required")
	delete(refs, "manual")
	report["alignment"], report["required_changes"] = "mismatch", "revise"
	verify := add("verification", value.Map{"disposition": "confirmed", "required_changes": "revise"})
	refs["verification"] = "verification"
	check(refs, "")
	value.Obj(verify["record"])["commits"] = pins
	check(refs, "publication_blocked")
}
