package alternatives

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// AssessedPlan uses original completed evidence as design context only.
func AssessedPlan(ctx context.Context, store *tasks.Store, consumer string) (value.Map, error) {
	snapshot, err := store.AssessedStages(consumer)
	if err != nil {
		return nil, err
	}
	stages := value.Obj(snapshot["stages"])
	inventory := value.Obj(stages["inventory"])
	request := value.Obj(value.Obj(inventory["assigned"])["request"])
	if request != nil {
		return requestedPlan(ctx, store, value.String(snapshot["owner"]), consumer, value.String(request["path"]))
	}
	return assessedPlan(ctx, value.String(snapshot["owner"]), consumer, stages)
}

func assessedDependencies(step Step, refs value.Map) value.Map {
	deps := value.Map{}
	switch step.Stage {
	case "inventory":
		deps["assessment"] = refs["assessment"]
	case "comparison", "interactions":
		deps["assessment"], deps["inventory"] = refs["assessment"], refs["inventory"]
		if step.Stage == "interactions" {
			for label, key := range refs {
				if id, ok := strings.CutPrefix(label, "selection:"); ok {
					deps["selection_"+id] = key
				}
			}
		}
	case "selection":
		deps["assessment"], deps["comparison"] = refs["assessment"], refs["comparison:"+step.Decision]
	case "alignment":
		deps["assessment"], deps["interactions"] = refs["assessment"], refs["interactions"]
	case "verification":
		deps["alignment"] = refs["alignment"]
	}
	return deps
}

func assessedPlan(ctx context.Context, owner, consumer string, stages value.Map) (value.Map, error) {
	return assessedPlanWithEvidence(ctx, owner, consumer, stages, nil)
}

func assessedPlanWithEvidence(ctx context.Context, owner, consumer string, stages value.Map, consumed *[]any) (value.Map, error) {
	gate := Gate{HasPR: true, Fix: consumer == fixOwner, Records: map[string]Record{}, UserChoices: map[string]value.Map{}, selectionPolicies: map[string]value.Map{}}
	refs, files := value.Map{}, value.Map{}
	evidence := []any{}
	reply := value.Map{"references": refs, "initial_review": true, "design_context": true, "current_alignment_required": true, "release_reviewers": false}
	var current Step
	var key string
	step, err := gate.next(func(label string) (value.Map, bool, error) {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		stage, decision, _ := strings.Cut(label, ":")
		current = Step{Stage: stage, Decision: decision}
		row := value.Obj(stages[label])
		if row == nil {
			return nil, false, nil
		}
		key = value.String(row["key"])
		record := value.Obj(row["record"])
		if err := gate.restore(ctx, current, row, assessedDependencies(current, refs), files); err != nil {
			return nil, false, err
		}
		refs[label], files[key] = key, record["reference"]
		evidence = append(evidence, record["reference"])
		gate.Records[label] = Record{value.Obj(record["report"]), value.String(record["native_handle"])}
		return gate.report(label)
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		reply["outcome"], reply["stage"], reply["reason"] = "recovery_required", current.Stage, err.Error()
		reply["next_task"] = value.Map{"key": key}
		return reply, nil
	}
	reply["outcome"], reply["release_reviewers"] = step.Outcome, step.ReleaseReviewers
	switch step.Outcome {
	case "review_required":
		_, provider, err := tasks.AssessedIdentity(owner, step.Stage, step.Decision)
		if err != nil {
			return nil, err
		}
		next := value.Map{"kind": "assessed-alternatives", "skill": owner, "stage": step.Stage, "dependencies": assessedDependencies(step, refs), "definition": value.Map{"skill_identity": provider}}
		if step.Decision != "" {
			next["decision"] = step.Decision
		}
		reply["stage"], reply["next_task"] = step.Stage, next
	case "choice_pending":
		row := value.Obj(stages["selection:"+step.Decision])
		inputs := value.Obj(value.Obj(row["components"])["inputs"])
		reply["next_task"] = value.Map{"key": key, "comparison_sha256": value.Obj(inputs["assessed_comparison"])["sha256"]}
		reply["can_prompt"] = gate.selectionPolicies[step.Decision]["mode"] != "automatic"
		comparison := gate.Records["comparison:"+step.Decision].Report
		result, err := AssessedComparison(comparison, gate.Records["assessment"].Report, value.String(comparison["rubric"]), gate.Target, true)
		if err != nil {
			return nil, err
		}
		reply["weights"], reply["scores"] = result["weights"], selectionScores(result)
	}
	if consumed != nil {
		*consumed = evidence
	}
	if step.ReleaseReviewers {
		reply["governing_evidence"] = evidence
	}
	if step.RequiredChanges != "" {
		reply["required_changes"] = step.RequiredChanges
		if step.Outcome == "mismatch_verified" {
			reply["head"] = alignmentHead(value.Obj(stages["alignment"]))
		}
	}
	return reply, nil
}

func (g *Gate) restore(ctx context.Context, step Step, row, deps, files value.Map) error {
	if value.Text(row["problem"]) {
		return errors.New(value.String(row["problem"]))
	}
	managed, record := value.Obj(row["managed"]), value.Obj(row["record"])
	if !value.Text(record["native_handle"]) || !value.Text(record["reference"]) {
		return errors.New("missing original assessed execution")
	}
	retained := value.Obj(managed["dependencies"])
	if len(retained) != len(deps) {
		return errors.New("assessed prerequisites changed")
	}
	inputs := value.Obj(value.Obj(row["components"])["inputs"])
	for label, key := range deps {
		path := value.String(files[value.String(key)])
		if label == "inventory" && step.Stage == "comparison" && value.Text(row["original_inventory"]) {
			path = value.String(row["original_inventory"])
		}
		if path == "" || retained[label] != key {
			return fmt.Errorf("original %s dependency changed", label)
		}
		resource, err := tasks.ResourceContext(ctx, path)
		if err != nil || !value.Equal(resource, inputs["assessed_"+label]) {
			return fmt.Errorf("original %s result changed", label)
		}
	}
	target := value.String(value.Obj(record["commits"])["target"])
	if step.Stage == "inventory" {
		g.Target = target
	}
	if step.Stage != "assessment" && (target == "" || target != g.Target) {
		return errors.New("target revision changed between decisions")
	}
	if step.Stage == "selection" {
		policy := value.Obj(value.Obj(row["assigned"])["policy"])
		g.selectionPolicies[step.Decision] = value.Obj(policy["selection"])
		report := value.Obj(record["report"])
		if answer := value.Obj(value.Obj(row["assigned"])["answer"]); answer != nil {
			if report["mode"] != "manual" || answer["choice"] != report["choice"] || answer["comparison_sha256"] != value.Obj(inputs["assessed_comparison"])["sha256"] {
				return errors.New("original user choice changed")
			}
		}
		if report["mode"] == "manual" {
			path := value.String(value.Obj(value.Obj(managed["definition"])["inputs"])["user_choice"])
			if path == "" {
				return errors.New("manual choice needs its original source")
			}
			resource, err := tasks.ResourceContext(ctx, path)
			if err != nil || resource["kind"] != "file" || !value.Equal(resource, inputs["user_choice"]) {
				return errors.New("manual choice source changed")
			}
			g.UserChoices[step.Decision] = value.Map{"choice": report["choice"], "user_source": path}
		}
	}
	return nil
}

// RequestedPlan resumes the dedicated user's invocation across restarts. A
// new invocation keeps the shared purpose but cannot inherit prior answers.
func RequestedPlan(ctx context.Context, store *tasks.Store, owner, path string) (value.Map, error) {
	return requestedPlan(ctx, store, owner, owner, path)
}
func requestedPlan(ctx context.Context, store *tasks.Store, owner, consumer, path string) (value.Map, error) {
	snapshot, err := store.RequestedStages(ctx, owner, path)
	if err != nil {
		return nil, err
	}
	return planForRequest(ctx, snapshot, owner, consumer)
}

func planForRequest(ctx context.Context, snapshot value.Map, owner, consumer string) (value.Map, error) {
	plan, err := assessedPlan(ctx, owner, consumer, value.Obj(snapshot["stages"]))
	if err != nil || plan["outcome"] != "review_required" || plan["stage"] == "assessment" {
		return plan, err
	}
	item := value.Obj(plan["next_task"])
	label := value.String(item["stage"])
	if value.Text(item["decision"]) {
		label += ":" + value.String(item["decision"])
	}
	previous := value.Obj(value.Obj(snapshot["prior"])[label])
	if previous != nil {
		item = value.Merge(previous, item)
		delete(item, "answer")
		plan["next_task"] = item
	}
	definition := value.Obj(item["definition"])
	inputs := value.Obj(definition["inputs"])
	if inputs == nil {
		inputs = value.Map{}
		definition["inputs"] = inputs
	}
	delete(inputs, "user_choice")
	delete(inputs, "alternatives_reassessment")
	inputs["alternatives_request"] = value.Obj(snapshot["request"])["path"]
	return plan, nil
}

func alignmentHead(row value.Map) string {
	return value.String(value.Obj(value.Obj(row["record"])["commits"])["head"])
}

// CurrentRequest compares the saved alignment with the controller's pinned PR.
// Earlier stages can proceed without fetching the PR.
func CurrentRequest(ctx context.Context, store *tasks.Store, owner, path string, current func() (github.Pull, error)) (value.Map, error) {
	snapshot, err := store.RequestedStages(ctx, owner, path)
	if err != nil {
		return nil, err
	}
	plan, err := planForRequest(ctx, snapshot, owner, owner)
	if err != nil || !value.Text(value.Obj(plan["references"])["alignment"]) {
		return plan, err
	}
	live, err := current()
	if err != nil {
		return nil, err
	}
	row := value.Obj(value.Obj(snapshot["stages"])["alignment"])
	if live.Head == "" || alignmentHead(row) != live.Head || !matchesPR(ctx, row, live) {
		return value.Map{"outcome": "alignment_blocked", "release_reviewers": false, "references": plan["references"]}, nil
	}
	fresh, err := store.RequestedStages(ctx, owner, path)
	if err != nil || !value.Equal(snapshot, fresh) {
		return nil, errors.New("manual assessment changed during live alignment check")
	}
	return plan, nil
}

// CheckedAssessedPlan projects the consumer's effective configuration for
// inspection. Publication still requires a separate approved operation.
func CheckedAssessedPlan(ctx context.Context, store *tasks.Store, consumer, path string, options value.Map, analysisOnly bool, api github.API) (value.Map, error) {
	if consumer != reviewOwner && consumer != fixOwner {
		return nil, errors.New("expected review or fix owner")
	}
	if value.Obj(options["alternatives"])["enabled"] == false {
		return value.Map{"outcome": "disabled", "release_reviewers": true}, nil
	}
	var plan value.Map
	var err error
	if path != "" {
		plan, err = CurrentRequest(ctx, store, consumer, path, func() (github.Pull, error) {
			return github.FetchPull(ctx, api, value.String(store.Subject["repository"]), value.String(store.Subject["pr"]))
		})
	} else {
		plan, err = AssessedPlan(ctx, store, consumer)
	}
	if err != nil {
		return nil, err
	}
	return publicationPlan(plan, options, analysisOnly), nil
}

func publicationPlan(plan, options value.Map, analysisOnly bool) value.Map {
	if plan["outcome"] == "mismatch_verified" && (analysisOnly || value.Obj(options["permissions"])["post_review"] != true) {
		return value.Map{"outcome": "publication_blocked", "release_reviewers": false, "references": plan["references"]}
	}
	return plan
}

func selectionScores(compared value.Map) []any {
	scores := []any{}
	for _, raw := range value.List(compared["solutions"]) {
		option := value.Obj(raw)
		scores = append(scores, value.Map{"id": option["id"], "total": option["total"], "feasible": option["feasible"], "material_doubts": option["material_doubts"]})
	}

	return scores
}
