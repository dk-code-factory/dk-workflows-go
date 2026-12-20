package workflow

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// reviewerStages selects each distinct configured reviewer stage once. Repeated
// calls remain in the body, where only each_cycle reviewers are selected.
type reviewerStage struct {
	Invocation config.Invocation
	Binding    *StageBinding
	Origins    []string
}

func reviewerAssignmentKey(call config.Invocation, binding *StageBinding) string {
	if binding == nil {
		return value.MustDigest(call)
	}
	return value.MustDigest(value.Map{"invocation": call, "binding": binding})
}

func (e *Engine) reviewerStages(request Request, tasks [][]config.Invocation) ([]reviewerStage, error) {
	var stages []reviewerStage
	seen := map[string]int{}
	index := 0
	for _, group := range tasks {
		for _, call := range group {
			slot := fmt.Sprintf("%s/%d", request.ID, index)
			index++
			if call.Skill != "dk-workflows:dk-pr-reviewers-run" {
				continue
			}
			binding := request.Binding
			if raw, exists := value.Obj(request.Inputs["task_bindings"])[slot]; exists {
				var err error
				binding, err = parseStageBinding(raw)
				if err != nil {
					return nil, err
				}
			}
			key := reviewerAssignmentKey(call, binding)
			origins := policyChildOrigins(request, index-1)
			if prior, ok := seen[key]; ok {
				stages[prior].Origins = appendPolicyOrigins(stages[prior].Origins, origins...)
			} else {
				seen[key] = len(stages)
				stages = append(stages, reviewerStage{Invocation: call, Binding: binding, Origins: origins})
			}
		}
	}
	return stages, nil
}

type reviewerStageResults struct {
	outcomes, missing []Outcome
}

func (e *Engine) runReviewerStages(ctx context.Context, request Request, stages []reviewerStage, phase string, prior []Outcome, ancestors []string) (reviewerStageResults, error) {
	var results reviewerStageResults
	seen := map[string]bool{}
	failed := map[string]Outcome{}
	// Pin each reviewer's first declared slot before executing any stage. A
	// failed optional stage may stop before reaching that reviewer; a later
	// stage must still claim the same retained task, including on next resume.
	scheduled := map[string]map[string]string{"start": {}, "end": {}}
	ids := scheduled[phase]
	required := map[string]map[string]bool{"start": {}, "end": {}}
	reviewIntegrations := map[string][]config.IntegrationRequirement{}
	integrationSlots := map[string][]config.IntegrationRequirement{}
	policyOrigins := map[string][]string{}
	plans := make([][][]config.Invocation, len(stages))
	for n, stage := range stages {
		call := stage.Invocation
		groups, _, err := e.Config.Plan(call.Skill, "reviewers", e.Repository, e.Upstream, call.Options)
		if err != nil {
			return results, err
		}
		plans[n] = groups
		index := 0
		for _, group := range groups {
			for _, reviewer := range group {
				key := reviewerAssignmentKey(reviewer, stage.Binding)
				for when, slots := range scheduled {
					if reviewer.Schedule != when && reviewer.Schedule != "both" {
						continue
					}
					if slots[key] == "" {
						slots[key] = fmt.Sprintf("%s/reviewer-stages/%d/%s/%d", request.ID, n, when, index)
						reviewIntegrations[key] = reviewer.Integrations
					}
					if call.Required && reviewer.Required {
						required[when][key] = true
					}
					integrationSlots[fmt.Sprintf("%s/reviewer-stages/%d/%s", request.ID, n, when)] = call.Integrations
					if when == phase {
						for _, origin := range stage.Origins {
							policyOrigins[key] = appendPolicyOrigins(policyOrigins[key], fmt.Sprintf("%s/%d", origin, index))
						}
					}
				}
				index++
			}
		}
	}
	missing, blocked, err := e.pinBoundaryReviewers(ctx, request.ID, phase, scheduled, required)
	if err != nil {
		return results, err
	}
	for _, slots := range scheduled {
		for key, id := range slots {
			if id != "" {
				integrationSlots[id] = reviewIntegrations[key]
			}
		}
	}
	if _, err := e.pinIntegrationSlots(ctx, integrationSlots); err != nil {
		return results, err
	}
	for _, id := range missing {
		results.missing = append(results.missing, Outcome{ID: id, State: "blocked", Error: "retained required reviewer is missing or changed", Report: value.Map{"complete": false}})
	}
	for n, stage := range stages {
		call := stage.Invocation
		groups := plans[n]
		if !hasReviewerPhase(groups, phase) {
			continue
		}
		child := request
		child.ID = fmt.Sprintf("%s/reviewer-stages/%d/%s", request.ID, n, phase)
		child.Invocation = call
		child.Binding = stage.Binding
		child.ReviewerPhase = phase
		child.seenReviewers = seen
		child.failedReviewers = failed
		child.reviewerIDs = ids
		child.omittedReviewers = blocked
		child.policyOrigins = append([]string{}, stage.Origins...)
		child.policyReviewerOrigins = policyOrigins
		previous := append(prior[:len(prior):len(prior)], results.outcomes...)
		child = child.withControllerEvidence("previous", dependencyOutcomes(previous))
		out, err := e.execute(integrateOutcomes(ctx, previous), child, ancestors)
		out.Optional, out.configuredReview = !call.Required, true
		if err != nil {
			out.Error = err.Error()
		}
		if children, _ := out.Report["tasks"].([]Outcome); err != nil || len(children) != 0 || len(missing) == 0 {
			results.outcomes = append(results.outcomes, out)
		}
		if call.Required && (err != nil || !out.Complete) {
			if err == nil {
				err = fmt.Errorf("required %s reviewers incomplete", phase)
			}
			return results, err
		}
	}
	return results, nil
}

func (e *Engine) reviewers(ctx context.Context, request Request, ancestors []string) (Outcome, error) {
	groups, settings, err := e.Config.Plan(request.Invocation.Skill, "reviewers", e.Repository, e.Upstream, request.Invocation.Options)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if request.policyReviewerOrigins == nil {
		request.policyReviewerOrigins = map[string][]string{}
		index := 0
		for _, group := range groups {
			for _, call := range group {
				key := reviewerAssignmentKey(call, request.Binding)
				request.policyReviewerOrigins[key] = appendPolicyOrigins(request.policyReviewerOrigins[key], policyChildOrigins(request, index)...)
				index++
			}
		}
	}
	if request.ReviewerPhase == "" && !request.reviewersInPlan {
		if !hasReviewerPhase(groups, "start") && !hasReviewerPhase(groups, "end") {
			request.reviewersInPlan = true
			return e.reviewers(ctx, request, ancestors)
		}
		var all []Outcome
		for _, phase := range []string{"start", "each_cycle", "end"} {
			child := request
			if phase != "each_cycle" {
				child.ID += "/" + phase
			}
			child.ReviewerPhase = phase
			child = child.withControllerEvidence("previous", dependencyOutcomes(all))
			out, err := e.reviewers(integrateOutcomes(ctx, all), child, ancestors)
			all = append(all, out)
			if err != nil {
				return aggregate(request.ID, all), err
			}
		}
		return aggregate(request.ID, all), nil
	}
	phase := request.ReviewerPhase
	if phase == "" {
		phase = "each_cycle"
	}
	var selected [][]config.Invocation
	seen := request.seenReviewers
	if seen == nil {
		seen = map[string]bool{}
	}
	planned := map[string]bool{}
	failed := request.failedReviewers
	if failed == nil {
		failed = map[string]Outcome{}
	}
	for _, group := range groups {
		var matching []config.Invocation
		for _, call := range group {
			schedule := call.Schedule
			if schedule == "" {
				schedule = "each_cycle"
			}
			if schedule == phase || schedule == "both" && (phase == "start" || phase == "end") {
				if phase != "each_cycle" {
					key := reviewerAssignmentKey(call, request.Binding)
					if request.omittedReviewers[key] {
						continue
					}
					if prior, exists := failed[key]; exists {
						if call.Required {
							prior.Optional = false
							return aggregate(request.ID, []Outcome{prior}), fmt.Errorf("required %s reviewer previously failed or was incomplete; explicit retry required", phase)
						}
						continue
					}
					if seen[key] || planned[key] {
						continue
					}
					planned[key] = true
				}
				matching = append(matching, call)
			}
		}
		if len(matching) != 0 {
			selected = append(selected, matching)
		}
	}
	if value.String(settings.Options["execution"]) == "parallel" {
		var all []config.Invocation
		for _, g := range selected {
			all = append(all, g...)
		}
		selected = nil
		if len(all) != 0 {
			selected = [][]config.Invocation{all}
		}
	} else {
		var serial [][]config.Invocation
		for _, g := range selected {
			for _, call := range g {
				serial = append(serial, []config.Invocation{call})
			}
		}
		selected = serial
	}
	if phase == "each_cycle" {
		request.ReviewerPhase = ""
	} else {
		if request.hasControllerEvidence("previous") {
			request = request.withControllerEvidence("review_context", request.Inputs["previous"])
		} else {
			// Preserve legacy reviewer inputs without endorsing unverified input.
			request.Inputs = value.Merge(request.Inputs, value.Map{"review_context": request.Inputs["previous"]})
		}
	}
	// The stage's global cap also bounds all phases, without changing Engine
	// state shared with parallel siblings.
	local := *e
	if cap := value.Int(settings.Options["max_parallel"]); cap > 0 {
		if local.Concurrency < 1 {
			local.Concurrency = 4
		}
		if cap < local.Concurrency {
			local.Concurrency = cap
		}
	}
	outcomes, err := local.groupsForRole(ctx, request, selected, ancestors, "reviewer")
	if phase != "each_cycle" {
		index := 0
		for _, group := range selected {
			for _, call := range group {
				if index < len(outcomes) {
					key := reviewerAssignmentKey(call, request.Binding)
					if outcomes[index].Complete && outcomes[index].Error == "" {
						seen[key] = true
					} else {
						failed[key] = outcomes[index]
					}
				}
				index++
			}
		}
	}
	out := aggregate(request.ID, outcomes)
	if phase == "each_cycle" && err == nil {
		for _, candidate := range outcomes {
			out.currentReview = out.currentReview || currentFixReview(candidate)
		}
	}
	return out, err
}

func hasReviewerPhase(groups [][]config.Invocation, phase string) bool {
	for _, group := range groups {
		for _, call := range group {
			if call.Schedule == phase || call.Schedule == "both" {
				return true
			}
		}
	}
	return false
}

func omittedConfiguredReview(out Outcome) bool {
	return out.configuredReview && out.Optional && !outcomeSatisfied(out) &&
		len(value.List(out.Report["findings"])) == 0 && len(value.List(out.Report["blockers"])) == 0
}

// Hoisted phases can disappear from effective configuration before any leaf is
// admitted. Pin their originally required assignments for both boundaries at
// the first phase, outside the ordinary child checkpoint.
func (e *Engine) pinBoundaryReviewers(ctx context.Context, owner, phase string, scheduled map[string]map[string]string,
	required map[string]map[string]bool) ([]string, map[string]bool, error) {
	if e.Lifecycle == nil {
		return nil, nil, nil
	}
	var missing []string
	blocked := map[string]bool{}
	err := e.Lifecycle.PolicyControl(ctx, func(control value.Map) error {
		record := value.Obj(control["go_required_boundary_reviewers"])
		if record == nil {
			if control["go_required_boundary_reviewers"] != nil {
				return errors.New("retained required reviewer routing is damaged")
			}
			record = value.Map{}
		}
		for boundary, selected := range required {
			key := owner + "/" + boundary
			original := value.Obj(record[key])
			if original == nil {
				if record[key] != nil {
					return errors.New("retained required reviewer slots are damaged")
				}
				original = value.Map{}
			}
			priorSlots := map[string]string{}
			for id, assignment := range original {
				identity := value.String(assignment)
				if !value.Text(identity) || priorSlots[identity] != "" {
					return errors.New("retained required reviewer assignment is damaged")
				}
				priorSlots[identity] = id
				if boundary == phase && !selected[identity] {
					missing = append(missing, id)
				}
			}
			slots := scheduled[boundary]
			for identity, id := range slots {
				if prior := priorSlots[identity]; prior != "" && selected[identity] {
					slots[identity] = prior
				} else if original[id] != nil {
					// An edited or optional replacement cannot take ownership of
					// an original required slot, even before its first claim.
					if boundary == phase {
						blocked[identity] = true
						if selected[identity] && selected[value.String(original[id])] {
							missing = append(missing, id+"/selection/"+identity)
						}
					}
					slots[identity] = ""
				}
			}
			for identity, id := range slots {
				if id != "" && selected[identity] && original[id] == nil {
					original[id] = identity
				}
			}
			if len(original) > 0 {
				record[key] = original
			}
		}
		if len(record) > 0 {
			control["go_required_boundary_reviewers"] = record
		}
		return nil
	})
	sort.Strings(missing)
	return missing, blocked, err
}

func missingReviewerError(missing []Outcome) error {
	if len(missing) != 0 {
		return errors.New("retained required reviewer selection changed")
	}
	return nil
}
