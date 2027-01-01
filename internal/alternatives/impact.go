package alternatives

import (
	"context"
	"errors"
	"os"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ImpactPlan checks the live PR before releasing ordinary reviewers. It
// returns no approval and never posts a rejection.
func ImpactPlan(ctx context.Context, store *tasks.Store, loader config.Loader, upstream string, options value.Map, api github.API) (value.Map, error) {
	repo, pr := value.String(store.Subject["repository"]), value.String(store.Subject["pr"])
	effective, err := loader.Effective(reviewOwner, repo, upstream, options)
	if err != nil {
		return nil, err
	}
	policy := value.Obj(effective.Options["alternatives"])
	if policy["enabled"] == false {
		return value.Map{"outcome": "disabled", "release_reviewers": true}, nil
	}
	snapshot, err := store.LegacyAlternativeStages(reviewOwner)
	if err != nil {
		return nil, err
	}
	if snapshot["owner"] != reviewOwner {
		return nil, errors.New("impact requires incoming review evidence")
	}
	live, err := github.FetchPull(ctx, api, repo, pr)
	if err != nil {
		return nil, err
	}
	return impactPlan(ctx, value.Obj(snapshot["stages"]), policy, live)
}

func legacyAssignment(entry value.Map) value.Map {
	options := value.Obj(value.Obj(entry["components"])["options"])
	if assigned := value.Obj(options["alternatives"]); assigned != nil {
		return assigned
	}
	return value.Obj(options["architecture"])
}

func matchesPR(ctx context.Context, entry value.Map, live github.Pull) bool {
	definition := value.Obj(value.Obj(entry["managed"])["definition"])
	inputs := value.Obj(value.Obj(entry["components"])["inputs"])
	for _, key := range []string{"alternatives_current_pr", "architecture_current_pr"} {
		path := value.String(value.Obj(definition["inputs"])[key])
		if path == "" {
			continue
		}
		capture, err := tasks.ResourceContext(ctx, path)
		if err != nil || capture["kind"] != "file" || !value.Equal(capture, inputs[key]) {
			return false
		}
		data, err := os.ReadFile(path)
		if err != nil || value.Hash(data) != capture["sha256"] {
			return false
		}
		metadata, err := value.Object(data)
		return err == nil && metadata["body"] == live.Body && metadata["headRefOid"] == live.Head
	}
	return false
}

func impactPlan(ctx context.Context, stages, policy value.Map, live github.Pull) (value.Map, error) {
	return checkedImpact(ctx, stages, policy, live, false)
}

func checkedImpact(ctx context.Context, stages, policy value.Map, live github.Pull, reconcile bool) (value.Map, error) {
	blocked := func(outcome, stage string) value.Map {
		return value.Map{"outcome": outcome, "stage": stage, "release_reviewers": false}
	}
	impact := value.Obj(stages["impact"])
	if impact == nil {
		return blocked("impact_required", "impact"), nil
	}
	record := value.Obj(impact["record"])
	pins := value.Obj(record["commits"])
	if impact["problem"] != nil {
		return blocked("recovery_required", "impact"), nil
	}
	if !value.Text(pins["base"]) || pins["head"] != live.Head || pins["target"] != live.BaseTip || !matchesPR(ctx, impact, live) {
		return blocked("impact_required", "impact"), nil
	}
	assessment, comparison, selection := value.Obj(stages["assessment"]), value.Obj(stages["comparison"]), value.Obj(stages["selection"])
	required := value.Obj(value.Obj(assessment["record"])["report"])["required"] != false
	reviewSkill := config.CanonicalSkill(value.String(policy["review_skill"]))
	if reviewSkill == "dk-workflows:dk-issue-alternatives" || reviewSkill == "dk-workflows:dk-pr-alternatives" {
		reviewSkill = "dk-workflows:dk-alternatives-review"
	}
	for _, stage := range []string{"assessment", "comparison"} {
		if stage == "comparison" && !required {
			break
		}
		entry := value.Obj(stages[stage])
		skill := value.Obj(value.Obj(entry["components"])["skill"])
		if !value.Text(reviewSkill) || config.CanonicalSkill(value.String(skill["identity"])) != reviewSkill {
			return blocked("analysis_required", stage), nil
		}
	}
	deps, records := value.Map{}, value.Map{}
	for name := range value.Obj(legacyAssignment(impact)["dependencies"]) {
		if name != "assessment" && name != "comparison" && name != "selection" {
			return blocked("recovery_required", "impact"), nil
		}
		entry := value.Obj(stages[name])
		if entry == nil || entry["problem"] != nil || !value.Text(value.Obj(entry["record"])["reference"]) {
			return blocked("recovery_required", name), nil
		}
		deps[name], records[name] = entry["key"], entry["record"]
		if name == "selection" {
			if !value.Text(impact["selection_reference"]) {
				return blocked("recovery_required", "impact"), nil
			}
			records[name] = value.Map{"reference": impact["selection_reference"]}
		}
	}
	var chain legacyComparisonState
	if err := chain.validate(ctx, reviewOwner, "impact", impact, deps, records); err != nil {
		reply := blocked("recovery_required", "impact")
		reply["reason"] = err.Error()
		return reply, nil
	}
	if value.Obj(record["report"])["impact"] != "nonmaterial" {
		return blocked("analysis_required", "impact"), nil
	}
	if !required && deps["assessment"] == nil || required && deps["comparison"] == nil {
		return blocked("impact_required", "impact"), nil
	}
	if required {
		scoring := value.Obj(policy["scoring"])
		pinned := value.Map{"profile": scoring["profile"]}
		switch scoring["profile"] {
		case "auto":
			pinned["profile_selection_prompt"] = scoring["profile_selection_prompt"]
		case "custom":
			pinned["custom_prompt"] = scoring["custom_prompt"]
		}
		if !value.Equal(value.Obj(legacyAssignment(comparison)["policy"])["scoring"], pinned) {
			return blocked("analysis_required", "comparison"), nil
		}
		if !value.Equal(value.Obj(legacyAssignment(selection)["policy"])["auto_pick"], policy["auto_pick"]) {
			return blocked("analysis_required", "selection"), nil
		}
		if value.Obj(legacyAssignment(selection)["dependencies"])["impact"] == nil && (deps["selection"] == nil || impact["selection_reference"] != value.Obj(selection["record"])["reference"]) {
			return blocked("impact_required", "selection"), nil
		}
	}
	reply, err := legacyTraversal(ctx, reviewOwner, reviewOwner, stages, impact)
	if err != nil {
		return nil, err
	}
	reply["initial_review"] = false
	if reply["outcome"] == "skipped" {
		reply["current_alignment_required"] = false
		reply["current_evidence"] = impact["key"]
		return reply, nil
	}
	if reply["outcome"] != "planned" && reply["outcome"] != "mismatch_verified" {
		return reply, nil
	}
	alignment := value.Obj(stages["alignment"])
	if !value.Equal(value.Obj(alignment["record"])["commits"], pins) || !matchesPR(ctx, alignment, live) {
		return blocked("impact_required", "alignment"), nil
	}
	if reply["outcome"] == "mismatch_verified" {
		if !value.Equal(value.Obj(value.Obj(stages["verification"])["record"])["commits"], pins) {
			return blocked("impact_required", "verification"), nil
		}
		if !reconcile {
			reply["outcome"] = "publication_blocked"
		}
	} else {
		reply["outcome"] = "aligned"
	}
	reply["current_alignment_required"] = false
	return reply, nil
}
