package alternatives

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// IncomingGate verifies the caller's explicit references against a single
// retained whole-problem review, including the original native reports.
func IncomingGate(ctx context.Context, store *tasks.Store, options, refs value.Map, analysisOnly bool, j publication.Journal, api github.API) (value.Map, error) {
	if value.Obj(options["alternatives"])["enabled"] == false {
		return value.Map{"outcome": "disabled", "release_reviewers": true}, nil
	}
	snapshot, err := store.LegacyAlternativeStages(reviewOwner)
	if err != nil {
		return nil, err
	}
	if snapshot["owner"] != reviewOwner {
		return nil, errors.New("incoming review evidence required")
	}
	plan, err := incomingGate(ctx, store.Subject, value.Obj(snapshot["stages"]), options, refs, analysisOnly, j, api)
	if err != nil {
		return nil, err
	}
	if refs["impact"] != nil && plan["release_reviewers"] == true {
		impact := value.Obj(value.Obj(value.Obj(snapshot["stages"])["impact"])["record"])
		plan["impact_reference"], plan["impact_commits"] = impact["reference"], impact["commits"]
	}
	fresh, err := store.LegacyAlternativeStages(reviewOwner)
	if err != nil || !value.Equal(snapshot, fresh) {
		return nil, errors.New("review evidence changed during gate evaluation")
	}
	return plan, nil
}

func incomingGate(ctx context.Context, subject, stages, options, refs value.Map, analysisOnly bool, j publication.Journal, api github.API) (value.Map, error) {
	policy := value.Obj(options["alternatives"])
	if !value.Text(refs["assessment"]) {
		return nil, errors.New("assessment key required")
	}
	for stage, key := range refs {
		switch stage {
		case "manual":
			if _, ok := key.(bool); !ok {
				return nil, errors.New("manual must be boolean")
			}
		case "review_operation":
			if !value.Text(key) {
				return nil, errors.New("review operation path required")
			}
		case "assessment", "comparison", "selection", "alignment", "verification", "impact":
			if !value.Text(key) || value.Obj(stages[stage])["key"] != key {
				return nil, fmt.Errorf("wrong %s key", stage)
			}
		default:
			return nil, fmt.Errorf("unknown review reference %s", stage)
		}
	}
	manual, impact := refs["manual"] == true, refs["impact"] != nil
	if manual && !originalManual(ctx, value.Obj(stages["assessment"])) {
		return nil, errors.New("restore original manual review request")
	}
	var live github.Pull
	read := func() error {
		var err error
		live, err = github.FetchPull(ctx, api, value.String(subject["repository"]), value.String(subject["pr"]))
		return err
	}
	var plan value.Map
	var err error
	if impact {
		if err := read(); err != nil {
			return nil, err
		}
		plan, err = checkedImpact(ctx, stages, policy, live, true)
	} else {
		plan, err = legacyPlan(ctx, reviewOwner, reviewOwner, stages)
	}
	if err != nil {
		return nil, err
	}
	for stage, key := range value.Obj(plan["references"]) {
		if refs[stage] != key {
			return nil, fmt.Errorf("missing %s reference", stage)
		}
		if !tasks.FixStageMatches(stage, value.Obj(value.Obj(stages[stage])["components"]), policy) {
			return nil, fmt.Errorf("current %s configuration differs from assignment", stage)
		}
	}
	plan["initial_review"] = !manual && !impact
	if plan["outcome"] == "skipped" {
		record := value.Obj(value.Obj(stages["assessment"])["record"])
		plan["reason"], plan["applicability_reference"] = value.Obj(record["report"])["reason"], record["reference"]
		if !impact {
			plan["current_evidence"] = refs["assessment"]
		}
		return plan, nil
	}
	if plan["outcome"] != "planned" && plan["outcome"] != "aligned" && plan["outcome"] != "mismatch_verified" {
		return plan, nil
	}
	pins := func(stage string) value.Map {
		return value.Obj(value.Obj(value.Obj(stages[stage])["record"])["commits"])
	}
	alignment := pins("alignment")
	mismatch := plan["outcome"] == "mismatch_verified"
	if !value.Text(alignment["head"]) || !value.Text(alignment["base"]) || !value.Text(alignment["target"]) || !impact && !value.Equal(pins("assessment"), alignment) || mismatch && !value.Equal(pins("verification"), alignment) {
		return nil, errors.New("inconsistent review revisions")
	}
	if !impact && (manual || mismatch) {
		if err := read(); err != nil {
			return nil, err
		}
		if manual && (live.Head != alignment["head"] || !matchesPR(ctx, value.Obj(stages["alignment"]), live)) {
			return value.Map{"outcome": "impact_required", "release_reviewers": false}, nil
		}
	}
	if !mismatch {
		plan["outcome"] = "aligned"
		return plan, nil
	}
	if live.Head == alignment["head"] && (analysisOnly || value.Obj(options["permissions"])["post_review"] != true) {
		return publicationPlan(plan, options, analysisOnly), nil
	}
	path := value.String(refs["review_operation"])
	if path == "" {
		return nil, errors.New("verified review operation required")
	}
	result, err := observeVerified(ctx, subject, stages, j, path, api, false, manual || impact, plan, nil)
	if err != nil {
		return nil, err
	}
	if result["current_head"] != live.Head {
		return nil, errors.New("PR changed during incoming review gate")
	}
	return result, nil
}

func originalManual(ctx context.Context, row value.Map) bool {
	inputs := value.Obj(value.Obj(row["components"])["inputs"])
	paths := value.Obj(value.Obj(value.Obj(row["managed"])["definition"])["inputs"])
	for _, name := range []string{"alternatives_request", "architecture_request"} {
		path := value.String(paths[name])
		if path == "" {
			continue
		}
		capture, err := tasks.ResourceContext(ctx, path)
		if err != nil || capture["kind"] != "file" || !value.Equal(capture, inputs[name]) {
			return false
		}
		data, err := os.ReadFile(path)
		if err != nil || value.Hash(data) != capture["sha256"] {
			return false
		}
		m, err := value.Object(data)
		return err == nil && text(m["instruction"]) && text(m["source"]) && text(m["id"]) && (len(m) == 3 || m["origin"] == "user" && m["skill"] == "dk-workflows:dk-pr-review-alternatives")
	}
	return false
}
