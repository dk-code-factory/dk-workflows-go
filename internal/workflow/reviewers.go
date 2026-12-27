package workflow

import (
	"context"
	"errors"
	"fmt"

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
	missing, blocked, err := e.pinRequiredReviewers(ctx, request.ID, phase, scheduled, required)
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
	results.missing = missingReviewerOutcomes(missing)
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
		out.Optional, out.configuredReview = optionalTask(call, err), true
		if err != nil {
			out.Error = err.Error()
		}
		if children, _ := out.Report["tasks"].([]Outcome); err != nil || len(children) != 0 || len(missing) == 0 {
			results.outcomes = append(results.outcomes, out)
		}
		if !out.Optional && (err != nil || !out.Complete) {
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
		boundaryMissing, err := e.pinStandaloneReviewers(ctx, request, groups)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		if !boundaryMissing && !hasReviewerPhase(groups, "start") && !hasReviewerPhase(groups, "end") {
			request.reviewersInPlan = true
			return e.reviewers(ctx, request, ancestors)
		}
		var all, prior []Outcome
		var selectionErr error
		for _, phase := range []string{"start", "each_cycle", "end"} {
			child := request
			if phase != "each_cycle" {
				child.ID += "/" + phase
			}
			child.ReviewerPhase, child.reviewerOwner = phase, request.ID
			child = child.withControllerEvidence("previous", dependencyOutcomes(prior))
			out, err := e.reviewers(integrateOutcomes(ctx, prior), child, ancestors)
			all = append(all, out)
			if err != nil && err != errRetainedReviewerSelection {
				return aggregate(request.ID, all), errors.Join(selectionErr, err)
			}
			if err != nil {
				selectionErr = errors.Join(selectionErr, err)
			} else {
				prior = append(prior, out)
			}
		}
		return aggregate(request.ID, all), selectionErr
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
			if matchesReviewerPhase(call, phase) {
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
		request.sequentialReviewers = true
		var serial [][]config.Invocation
		for _, g := range selected {
			for _, call := range g {
				serial = append(serial, []config.Invocation{call})
			}
		}
		selected = serial
	}
	var missing []Outcome
	if e.Lifecycle != nil && request.reviewerIDs == nil {
		var err error
		request, selected, missing, err = e.selectRetainedReviewers(ctx, request, phase, selected)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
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
	outcomes = append(outcomes, missing...)
	// Only selection drift alone permits later independent phases to run.
	if missingErr := missingReviewerError(missing); err == nil {
		err = missingErr
	} else if missingErr != nil {
		err = errors.Join(err, missingErr)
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
	if !out.configuredReview || !out.Optional || outcomeSatisfied(out) || !clearReviewReport(out.Report) {
		return false
	}
	if children, ok := out.Report["tasks"].([]Outcome); ok {
		for _, child := range children {
			if !iterationOutcomeSatisfied(child, true) {
				return false
			}
		}
	}
	return true
}

func clearReviewReport(report value.Map) bool {
	for _, field := range []string{"findings", "blockers", "concerns"} {
		if raw, exists := report[field]; exists {
			items, ok := raw.([]any)
			if !ok || len(items) != 0 {
				return false
			}
		}
	}
	return true
}
