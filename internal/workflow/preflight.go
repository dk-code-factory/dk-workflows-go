package workflow

import (
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var controlled = map[string]bool{
	"dk-workflows:dk-repo-decisions": true, "dk-workflows:dk-pr-decisions": true,
	"dk-workflows:dk-pr-iter": true, "dk-workflows:dk-pr-publish": true, "dk-workflows:dk-pr-review-post": true, "dk-workflows:dk-ci-approve": true, "dk-workflows:dk-ci": true, "dk-workflows:dk-config": true, "dk-workflows:dk-preferences": true,
	"dk-workflows:dk-alternatives-review": true, "dk-workflows:dk-issue-alternatives": true, "dk-workflows:dk-pr-alternatives": true, "dk-workflows:dk-pr-review-alternatives": true,
}

// Preflight resolves every selected stage before paying for a native leaf. A
// missing controller is never delegated to a model as a fallback coordinator.
func (e *Engine) Preflight(request Request) error { return e.preflight(request, nil) }
func (e *Engine) preflight(request Request, ancestors []string) error {
	skill := config.CanonicalSkill(request.Invocation.Skill)
	for _, parent := range ancestors {
		if skill != "" && skill == parent {
			return errors.New("recursive workflow invocation")
		}
	}
	if e.Handlers[skill] != nil {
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
		groups, settings, err := e.Config.Plan(skill, kind, e.Repository, e.Upstream, request.Invocation.Options)
		if err != nil {
			return err
		}
		if kind == "tasks" {
			if alternatives := value.Obj(settings.Options["alternatives"]); alternatives["enabled"] == true {
				groups = append([][]config.Invocation{{{Skill: value.String(alternatives["review_skill"]), Role: "reviewer", Options: value.Map{}, Required: true}}}, groups...)
			}
			if simplify := value.Obj(settings.Options["simplification"]); simplify["enabled"] == true {
				call, err := config.ParseInvocation(simplify["reviewer"])
				if err != nil {
					return err
				}
				call, err = e.Config.Configured(call, e.Repository, e.Upstream)
				if err != nil {
					return err
				}
				call, err = reviewerInvocation(call)
				if err != nil {
					return err
				}
				groups = append(groups, []config.Invocation{call})
			}
		}
		graphRequest := request
		if kind == "finalizers" {
			graphRequest.ID += "/finalizers"
		}
		if err := validateTaskDependencies(graphRequest, groups); err != nil {
			return err
		}
		index := 0
		for _, group := range groups {
			for _, call := range group {
				if kind == "reviewers" && call.Schedule != "" && call.Schedule != "each_cycle" {
					if e.Handlers[call.Skill] != nil || controlled[call.Skill] || call.Skill == "dk-workflows:dk-pr-fix" || call.Skill == "dk-workflows:dk-pr-review" || call.Skill == "dk-workflows:dk-pr-reviewers-run" {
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
				if err = e.preflight(Request{ID: childID, Invocation: call, Inputs: request.Inputs, Role: role}, ancestors); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
