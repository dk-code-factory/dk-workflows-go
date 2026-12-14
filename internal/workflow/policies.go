package workflow

import (
	"context"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
)

func policyContext(request Request) policies.Context {
	c := policies.Context{Task: request.ID}
	if request.Role == "implementation" || request.Role == "coding" {
		c.Mode = "implementation"
	} else if request.Role == "reviewer" {
		c.Mode = "review"
	}
	if paths := sourcePaths(request); paths != nil {
		c.Paths = append([]string{}, (*paths)...)
	}
	return c
}
func (e *Engine) checkDecisionPolicies(ctx context.Context, request Request) error {
	if request.DecisionPolicies == nil {
		return nil
	}
	// Composite envelopes do not consume source scope; scoped policies apply at
	// their actual leaves. A whole-workflow stop still prevents all new work.
	skill := request.Invocation.Skill
	if skill == "dk-workflows:dk-pr-fix" || skill == "dk-workflows:dk-pr-review" || skill == "dk-workflows:dk-pr-reviewers-run" || skill == "dk-workflows:dk-pr-iter" {
		if err := request.DecisionPolicies.Validate(); err != nil {
			return err
		}
		for _, b := range request.DecisionPolicies.Bindings {
			if b.Policy.StopWorkflow {
				return errors.New("explicit whole-workflow stop prevents new work")
			}
		}
		return nil
	}

	c := policyContext(request)
	evidence := value.Map{"inputs": request.policyInputs}
	if e.PolicyDirectory != "" {
		if paths := sourcePaths(request); paths != nil {
			selected, err := tasks.CaptureSelectedSources(ctx, e.PolicyDirectory, *paths, nil)
			if err != nil {
				return err
			}
			c.Paths = append(append([]string{}, selected.Files...), selected.Missing...)
			for _, route := range selected.Routes {
				if path := value.String(route); path != "" {
					c.Paths = append(c.Paths, path)
				}
			}
			evidence["sources"] = selected
		} else {
			resources, err := tasks.ContinuationResourceContext(ctx, e.PolicyDirectory)
			if err != nil {
				return err
			}
			evidence["sources"] = resources
		}
	}
	c.Evidence = value.MustDigest(evidence)
	_, err := policies.Evaluate(ctx, e.Lifecycle, request.DecisionPolicies, policies.Resolver{Locations: e.Config.Locations, Repository: e.Repository, Directory: e.PolicyDirectory}, c)
	return err
}
