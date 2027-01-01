package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// A direct merge may need a native incoming review to open an execution
// gate. Keep that assignment separate from the independent merge review.
// Only the configured execution gate can publish during this handoff.
func (r *Runtime) mergeGateOptions() (value.Map, error) {
	settings, err := r.Engine.Config.Effective(incomingOwner, r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return nil, err
	}
	groups, err := config.Groups(settings.Options["finalizers"])
	if err != nil {
		return nil, err
	}
	var gate any
	for _, group := range groups {
		for _, call := range group {
			if call.Skill != "dk-workflows:dk-ci-approve" {
				continue
			}
			if gate != nil || len(group) != 1 {
				return nil, errors.New("merge requires one independent fork execution finalizer")
			}
			call.Required = true
			gate = value.Clone(call)
		}
	}
	if gate == nil || value.Obj(settings.Options["permissions"])["approve_fork_ci"] != true {
		return nil, errors.New("configured incoming review does not permit fork execution")
	}
	return value.Map{"permissions": value.Map{"post_review": false, "edit_alternatives_decisions": false, "approve_pr": false, "merge_pr": value.Map{"enabled": false}}, "finalizers": []any{gate}}, nil
}

func (r *Runtime) directMergeCI(ctx context.Context, request Request, approved value.Map) error {
	if approved["authorize_merge"] != true || request.Inputs["analysis_only"] == true {
		return errors.New("explicit non-analysis merge authorization required")
	}
	switch approved["method"] {
	case "merge", "squash", "rebase":
	default:
		return errors.New("supported merge method required before fork review")
	}
	if err := servicepolicy.Dispatch(ctx, value.Map{"kind": "merge-pr", "target": r.PR, "approved": approved}); err != nil {
		return err
	}
	bound := value.Map{"kind": "merge-pr", "analysis_only": false, "pr": r.PR, "head": approved["head"], "base": approved["base"], "target": approved["target"]}
	next, err := r.ForkHandoff(ctx, "bridge", bound)
	if err != nil {
		return err
	}
	if next["action"] == "review" {
		options, err := r.mergeGateOptions()
		if err != nil {
			return err
		}
		review := request
		review.ID += "/incoming"
		review.Binding = nil
		review.controllerEvidence = nil
		review.Inputs = value.Map{"pr": r.PR, "head": approved["head"], "base": approved["base"], "target": approved["target"]}
		review.mergeGate = bound
		review.Invocation, err = r.Engine.Config.Configured(config.Invocation{Skill: incomingOwner, Required: true, Options: options, Instructions: request.Invocation.Instructions, Agent: request.Invocation.Agent}, r.Repository, r.Engine.Upstream)
		if err != nil {
			return err
		}
		if err = r.Engine.Preflight(review); err != nil {
			return err
		}
		ancestors, _ := ctx.Value(invocationAncestorsKey{}).([]string)
		result, err := r.Engine.execute(ctx, review, ancestors)
		if err != nil || !outcomeSatisfied(result) {
			return errors.Join(err, errors.New("complete the original incoming review before merge"))
		}
		next, err = r.ForkHandoff(ctx, "bridge", bound)
		if err != nil {
			return err
		}
	}
	if next["action"] != "observe-ci" {
		return errors.New("resolve outstanding fork gates or uncertain publications before merge")
	}
	// Standalone observation never dispatches repairs. The merge publisher
	// separately checks required jobs, skip dispositions and current attempts.
	groups, _, err := r.Engine.Config.Plan(incomingOwner, "finalizers", r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return err
	}
	var options value.Map
	for _, group := range groups {
		for _, call := range group {
			if call.Skill == "dk-workflows:dk-ci" {
				if options != nil {
					return errors.New("ambiguous CI observation options in incoming review")
				}
				options = value.Merge(value.Map{}, call.Options)
			}
		}
	}
	report, err := r.WaitCI(ctx, value.String(approved["head"]), "", options, false, nil)
	if err != nil || report["result"] != "success" {
		return errors.Join(err, errors.New("direct merge requires successful current CI"))
	}
	return nil
}

func (r *Runtime) checkMergeGate(request Request, p github.Pull) error {
	bound := request.mergeGate
	if bound == nil {
		return nil
	}
	if bound["pr"] != p.URL || bound["head"] != p.Head || bound["base"] != p.Base || bound["target"] != p.BaseTip {
		return errors.New("direct merge review source or target changed")
	}
	options, err := r.mergeGateOptions()
	if err != nil || !value.Equal(options, request.Invocation.Options) {
		return errors.Join(err, errors.New("direct merge execution gate changed"))
	}
	return nil
}
