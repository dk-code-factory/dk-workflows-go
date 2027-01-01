package workflow

import (
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

var controlled = map[string]bool{
	approverSkill:                    true,
	config.ValidationSkill:           true,
	ciFlakesSkill:                    true,
	"dk-workflows:dk-repo-onboard":   true,
	"dk-workflows:dk-repo-decisions": true, "dk-workflows:dk-pr-decisions": true,
	"dk-workflows:dk-pr-iter": true, "dk-workflows:dk-pr-publish": true, "dk-workflows:dk-pr-review-post": true, "dk-workflows:dk-ci-approve": true, "dk-workflows:dk-ci": true, "dk-workflows:dk-config": true, "dk-workflows:dk-preferences": true,
	"dk-workflows:dk-alternatives-review": true, "dk-workflows:dk-issue-alternatives": true, "dk-workflows:dk-pr-alternatives": true, "dk-workflows:dk-pr-review-alternatives": true,
}

// Preflight resolves every selected stage before paying for a native leaf. A
// missing controller is never delegated to a model as a fallback coordinator.
func (e *Engine) Preflight(request Request) error { return e.preflight(request, nil) }
func (e *Engine) preflight(request Request, ancestors []string) error {
	if err := request.Validation.Validate(); err != nil {
		return err
	}
	if request.ValidationProfile != nil {
		if err := request.ValidationProfile.Validate(); err != nil {
			return err
		}
	}
	skill := config.CanonicalSkill(request.Invocation.Skill)
	for _, parent := range ancestors {
		if skill != "" && skill == parent {
			return errors.New("recursive workflow invocation")
		}
	}
	for _, parent := range ancestors {
		if parent != incomingOwner {
			continue
		}
		if request.Role == "reviewer" && (isComposite(skill) || controlled[skill] || e.Handlers[skill] != nil) {
			return errors.New("incoming reviewer must be a read-only semantic leaf")
		}
		if skill == config.ValidationSkill || skill == "dk-workflows:dk-config" || skill == "dk-workflows:dk-preferences" || skill == "dk-workflows:dk-repo-onboard" {
			return errors.New("incoming review cannot select validation or configuration changes")
		}
	}
	if e.isController(request) {
		return nil
	}
	if controlled[skill] {
		return fmt.Errorf("deterministic handler required for %s; no native work was started", skill)
	}
	ancestors = append(append([]string{}, ancestors...), skill)
	kinds := []string{}
	switch skill {
	case "dk-workflows:dk-pr-fix", "dk-workflows:dk-pr-review":
		kinds = []string{"tasks", "finalizers"}
	case "dk-workflows:dk-pr-reviewers-run":
		kinds = []string{"reviewers"}
	}
	if len(kinds) == 0 {
		if e.Worker == nil {
			return errors.New("native worker unavailable")
		}
		_, err := ResolveRole(request)
		return err
	}
	for _, kind := range kinds {
		var groups [][]config.Invocation
		var err error
		if kind == "tasks" {
			var prefix, body [][]config.Invocation
			prefix, body, err = e.planGroups(request)
			groups = append(prefix, body...)
		} else {
			groups, _, err = e.Config.Plan(skill, kind, e.Repository, e.Upstream, request.Invocation.Options)
		}
		if err != nil {
			return err
		}
		graphRequest := request
		if kind == "finalizers" {
			graphRequest.ID += "/finalizers"
		}
		graph := groups
		if kind == "reviewers" {
			graphRequest, graph, err = e.retainedReviewerDependencyGraph(graphRequest, groups)
			if err != nil {
				return err
			}
		}
		if err := validateTaskDependencies(graphRequest, graph); err != nil {
			return err
		}
		index := 0
		for _, group := range groups {
			for _, call := range group {
				if kind == "reviewers" && call.Schedule != "" && call.Schedule != "each_cycle" {
					if e.isController(Request{Invocation: call, Inputs: request.Inputs}) || controlled[call.Skill] || call.Skill == "dk-workflows:dk-pr-fix" || call.Skill == "dk-workflows:dk-pr-review" || call.Skill == "dk-workflows:dk-pr-reviewers-run" {
						return errors.New("scheduled reviewers must be semantic leaves")
					}
					if worker, ok := e.Worker.(*ManagedWorker); ok && worker.Start.Run == "" {
						return errors.New("scheduled reviewers require --run for retained phase completion; no native work was started")
					}
				}
				role := ""
				if kind == "reviewers" {
					role = "reviewer"
					call, err = reviewerInvocation(call)
					if err != nil {
						return err
					}
				}
				childID := fmt.Sprintf("%s/%d", graphRequest.ID, index)
				index++
				if skill == incomingOwner {
					if call.Skill == "dk-workflows:dk-pr-feedback-address" && request.Inputs["action"] == "suggestion-prepare" {
						settings, err := e.Config.Effective(skill, e.Repository, e.Upstream, request.Invocation.Options)
						if err != nil {
							return err
						}
						if value.Obj(settings.Options["permissions"])["push_commits"] != true {
							return errors.New("current workflow permission denies publication: push_commits")
						}
					}
					resolved, err := ResolveRole(Request{Invocation: call})
					if err != nil {
						return err
					}
					if resolved.Role == "implementation" || resolved.Role == "coding" || call.Skill == "dk-workflows:dk-pr-iter" || call.Skill == "dk-workflows:dk-pr-fix" || call.Skill == "dk-workflows:dk-pr-feedback-address" {
						return errors.New("incoming review cannot select implementation work")
					}
				}
				if err = e.preflight(Request{incomingParent: incomingChild(request.Invocation, call), ID: childID, Invocation: call, Inputs: request.Inputs, Role: role, reviewerPlanOwned: kind == "tasks", Validation: request.Validation, ValidationProfile: request.ValidationProfile, DecisionPolicies: request.DecisionPolicies, policyRoot: request.policyRoot, policyOrigins: request.policyOrigins, development: request.development}, ancestors); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Managed feedback uses its controller; generated semantic assessments and
// standalone unstructured feedback retain native-leaf preflight and evidence.
func (e *Engine) isController(request Request) bool {
	skill := config.CanonicalSkill(request.Invocation.Skill)
	if request.feedbackSemantic || developmentAlternativesReviewer(request) {
		return false
	}
	if request.selectedFinalizer && e.Finalize != nil {
		return true
	}
	_, managed := e.Worker.(*ManagedWorker)
	if request.incomingParent != nil && incomingAction(skill) {
		return e.Handlers[skill] != nil
	}
	if skill == publishSkill && request.Inputs["publication"] == nil && (!managed || e.Workspace == nil || e.Lifecycle == nil) {
		return false
	}
	if skill == postReviewSkill && request.Inputs["publication"] == nil {
		return false
	}
	return e.Handlers[skill] != nil && (skill != "dk-workflows:dk-pr-feedback-address" || value.String(request.Inputs["action"]) != "" || managed && e.Workspace != nil && e.Lifecycle != nil)
}

// preflightNativeReviewer checks the selected native capability before source
// preparation and admission. Provider-side availability still depends on the
// provider opening the requested assignment and returning its terminal result.
func (e *Engine) preflightNativeReviewer(request Request) error {
	resolved, err := ResolveRole(request)
	if err != nil || resolved.Role != "reviewer" || e.isController(request) || isComposite(request.Invocation.Skill) {
		return nil
	}
	proof, err := externalReviewProof(resolved)
	if err != nil || proof.Identity != "" {
		return err
	}
	worker := e.Worker
	if managed, ok := worker.(*ManagedWorker); ok {
		worker = managed.Worker
	}
	sdk, ok := worker.(*SDKWorker)
	if !ok {
		// Injected workers own their assignment and capture rules.
		return nil
	}
	provider, _ := sdk.selection(resolved)
	if provider != agents.Codex && provider != agents.Claude {
		return diagnostics.Bind(errors.New("selected reviewer model has no supported restricted native provider"), "execution_capability_missing")
	}
	if resolved.Invocation.Skill != "" {
		_, err := e.Config.Behavior(resolved.Invocation.Skill, resolved.BehaviorRole, e.Repository, e.Upstream, resolved.Invocation.Behavior, resolved.Invocation.Options)
		return err
	}
	return nil
}
