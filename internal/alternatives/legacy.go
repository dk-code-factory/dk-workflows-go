package alternatives

import (
	"context"
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const (
	reviewOwner = "dk-workflows:dk-pr-review"
	fixOwner    = "dk-workflows:dk-pr-fix"
)

var legacyPrerequisites = map[string][]string{
	"assessment": {}, "comparison": {"assessment"}, "selection": {"comparison"},
	"alignment": {"comparison", "selection"}, "verification": {"alignment"}, "impact": {},
}

// LegacyPlan reconstructs a historical plan without authorizing publication.
func LegacyPlan(ctx context.Context, store *tasks.Store, consumer string) (value.Map, error) {
	return CheckedLegacyPlan(ctx, store, consumer, nil)
}

// CheckedLegacyPlan applies current fix policy to the same snapshot that
// supplies the original evidence. A nil policy requests historical inspection.
func CheckedLegacyPlan(ctx context.Context, store *tasks.Store, consumer string, policy value.Map) (value.Map, error) {
	if consumer == fixOwner && policy["enabled"] == false {
		return value.Map{"outcome": "disabled", "release_reviewers": true}, nil
	}
	snapshot, err := store.LegacyAlternativeStages(consumer)
	if err != nil {
		return nil, err
	}
	stages := value.Obj(snapshot["stages"])
	if consumer == fixOwner && snapshot["owner"] == fixOwner && policy != nil {
		for _, stage := range []string{"assessment", "comparison", "selection"} {
			entry := value.Obj(stages[stage])
			if entry != nil && entry["problem"] == nil && !tasks.FixStageMatches(stage, value.Obj(entry["components"]), policy) {
				return value.Map{"outcome": "reassessment_required", "release_reviewers": false, "stage": stage, "reason": "initial fix alternatives settings changed"}, nil
			}
		}
	}
	return legacyPlan(ctx, value.String(snapshot["owner"]), consumer, stages)
}

func legacyPlan(ctx context.Context, owner, consumer string, stages value.Map) (value.Map, error) {
	return legacyTraversal(ctx, owner, consumer, stages, nil)
}
func legacyTraversal(ctx context.Context, owner, consumer string, stages, impact value.Map) (value.Map, error) {
	refs, records := value.Map{}, value.Map{}
	reply := value.Map{"references": refs, "release_reviewers": false, "current_alignment_required": true, "design_context": true, "initial_review": true}
	if impact != nil {
		refs["impact"], records["impact"] = impact["key"], impact["record"]
	}
	var chain legacyComparisonState
	for _, stage := range []string{"assessment", "comparison", "selection", "alignment", "verification"} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dependencies := value.Map{}
		for _, name := range legacyPrerequisites[stage] {
			dependencies[name] = refs[name]
		}
		entry := value.Obj(stages[stage])
		if impact != nil && (stage == "alignment" || stage == "selection" && value.Obj(legacyAssignment(entry)["dependencies"])["impact"] != nil) {
			dependencies["impact"] = impact["key"]
		}
		if entry == nil {
			reply["outcome"], reply["stage"] = "review_required", stage
			reply["next_task"] = value.Map{"kind": "alternatives", "skill": owner, "stage": stage, "dependencies": dependencies}
			return reply, nil
		}
		recoverStage := func(err error) (value.Map, error) {
			reply["outcome"], reply["stage"], reply["reason"] = "recovery_required", stage, err.Error()
			reply["next_task"] = value.Map{"key": entry["key"]}
			return reply, nil
		}
		if err := chain.validate(ctx, owner, stage, entry, dependencies, records); err != nil {
			return recoverStage(err)
		}
		record := value.Obj(entry["record"])
		report := value.Obj(record["report"])
		refs[stage], records[stage] = entry["key"], record
		switch stage {
		case "assessment":
			if report["required"] == false {
				reply["outcome"], reply["release_reviewers"], reply["governing_evidence"] = "skipped", true, []any{record["reference"]}
				return reply, nil
			}
		case "selection":
			if report["choice"] == nil {
				reply["outcome"], reply["next_task"] = "choice_pending", value.Map{"key": entry["key"]}
				return reply, nil
			}
		case "alignment":
			if report["alignment"] == "aligned" || consumer == fixOwner && report["alignment"] == "mismatch" {
				evidence := []any{}
				for _, name := range []string{"assessment", "comparison", "selection", "alignment"} {
					if name != "assessment" || consumer == fixOwner {
						evidence = append(evidence, value.Obj(records[name])["reference"])
					}
				}
				reply["outcome"], reply["release_reviewers"], reply["governing_evidence"] = "planned", true, evidence
				reply["required_changes"] = report["required_changes"]
				if consumer == fixOwner {
					reply["initial_alignment"] = report["alignment"]
					reply["selected_approach"] = value.Obj(value.Obj(records["selection"])["report"])["choice"]
				}
				return reply, nil
			}
			if report["alignment"] != "mismatch" {
				reply["outcome"] = "alignment_blocked"
				return reply, nil
			}
		case "verification":
			reply["outcome"] = "alignment_blocked"
			if report["disposition"] == "confirmed" {
				reply["outcome"], reply["required_changes"] = "mismatch_verified", report["required_changes"]
			}
			return reply, nil
		}
	}
	return nil, errors.New("incomplete alternatives traversal")
}

type legacyComparisonState struct{ compared, scoring value.Map }

func (chain *legacyComparisonState) validate(ctx context.Context, owner, stage string, entry, dependencies, records value.Map) error {
	if value.Text(entry["problem"]) {
		return errors.New(value.String(entry["problem"]))
	}
	record := value.Obj(entry["record"])

	if !value.Text(record["native_handle"]) {
		return errors.New("original native invocation required")
	}
	components := value.Obj(entry["components"])
	assigned := legacyAssignment(entry)
	if assigned["stage"] != stage {
		return errors.New("original stage changed")
	}
	if assigned["owner"] != owner && !(assigned["owner"] == nil && owner == reviewOwner) {
		return errors.New("original owner changed")
	}
	inputs := value.Obj(components["inputs"])
	retained := value.Obj(value.Obj(entry["managed"])["dependencies"])
	if len(retained) != len(dependencies) || len(value.Obj(assigned["dependencies"])) != len(dependencies) {
		return errors.New("unexpected alternatives prerequisites")
	}
	for name, key := range dependencies {
		if retained[name] != key || value.Obj(assigned["dependencies"])[name] != key {
			return errors.New("original dependency key changed")
		}
		path := value.String(value.Obj(records[name])["reference"])
		if path == "" {
			return fmt.Errorf("missing original %s file", name)
		}
		expected, err := tasks.ResourceContext(ctx, path)
		if err != nil {
			return err
		}
		source := inputs["alternatives_"+name]
		if source == nil {
			source = inputs["architecture_"+name]
		}
		if !value.Equal(source, expected) {
			return fmt.Errorf("original %s input changed", name)
		}
	}
	report, policy := value.Obj(record["report"]), value.Obj(assigned["policy"])
	explicit := inputs["alternatives_request"] != nil || inputs["architecture_request"] != nil
	if report["complete"] != true {
		return errors.New("incomplete alternatives report")
	}
	if stage == "selection" && !value.Equal(assigned["comparison_scoring"], chain.scoring) {
		return errors.New("original comparison scoring changed")
	}
	if stage == "comparison" {
		if err := Evidence(report); err != nil {
			return err
		}
		calculated, err := Comparison(report, value.Obj(policy["scoring"]), true)
		if err != nil {
			return err
		}
		chain.compared, chain.scoring = calculated, value.Obj(policy["scoring"])
	} else if err := ValidateStage(stage, report, policy, chain.compared, explicit); err != nil {
		return err
	}
	if stage == "selection" && report["mode"] == "manual" {
		path := value.String(value.Obj(value.Obj(value.Obj(entry["managed"])["definition"])["inputs"])["user_choice"])
		if path == "" {
			return errors.New("manual choice path required")
		}
		source, err := tasks.ResourceContext(ctx, path)
		cited := false
		for _, ref := range value.List(report["evidence"]) {
			if ref == path {
				cited = true
			}
		}
		if err != nil || report["user_source"] != path || !cited || !value.Equal(source, inputs["user_choice"]) {
			return errors.New("restore the original cited manual choice")
		}
	}
	if stage == "verification" && record["native_handle"] == value.Obj(records["alignment"])["native_handle"] {
		return errors.New("independent verification required")
	}
	return nil
}
