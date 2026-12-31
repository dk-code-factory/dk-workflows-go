package alternatives

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// AssessedPlan uses original completed evidence as design context only.
func AssessedPlan(ctx context.Context, store *tasks.Store, consumer string) (value.Map, error) {
	snapshot, err := store.AssessedStages(consumer)
	if err != nil {
		return nil, err
	}
	return assessedPlan(ctx, value.String(snapshot["owner"]), consumer, value.Obj(snapshot["stages"]))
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
		reply["next_task"] = value.Map{"key": key}
	}
	if step.ReleaseReviewers {
		reply["governing_evidence"] = evidence
	}
	if step.RequiredChanges != "" {
		reply["required_changes"] = step.RequiredChanges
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
