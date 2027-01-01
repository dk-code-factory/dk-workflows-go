package workflow

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ForkHandoff reads an explicit standalone merge request. It cannot import
// approval authority from a report or a path supplied by a caller.
func (r *Runtime) ForkHandoff(ctx context.Context, action string, bound value.Map) (value.Map, error) {
	subject, err := tasks.Identity(r.Repository, r.PR)
	if err != nil || subject["pr"] != r.PR || bound["pr"] != r.PR || bound["kind"] != "merge-pr" || bound["analysis_only"] != false || action != "bridge" && action != "snapshot" {
		return nil, errors.New("expected an exact non-analysis merge request")
	}
	target := bound["base"]
	if v, ok := bound["target"]; ok {
		target = v
	}
	for _, raw := range []any{bound["head"], bound["base"], target} {
		sha := value.String(raw)
		if len(sha) != 40 || strings.Trim(sha, "0123456789abcdef") != "" {
			return nil, errors.New("full reviewed head and target required")
		}
	}
	if scope, ok := bound["upstream"]; ok && scope != r.Engine.Upstream {
		return nil, errors.New("review scope changed")
	}
	if ref, ok := bound["evidence"]; ok && !value.Text(ref) {
		return nil, errors.New("fork bridge evidence requires an incoming review reference")
	}
	options := value.Obj(bound["review_options"])
	if _, ok := bound["review_options"]; ok && options == nil {
		return nil, errors.New("review options must be an object")
	}
	settings, err := r.Engine.Config.Effective(incomingOwner, r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return nil, err
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return nil, err
	}
	result := value.Map{"request_digest": value.MustDigest(bound), "pr": r.PR, "head": bound["head"], "target": target, "ci_success": nil, "after_approval": []any{"dk-workflows:dk-ci", "dk-workflows:dk-pr-publish"}}
	pending := func() ([]any, error) {
		operations, e := journal.Operations(r.PR)
		if e != nil {
			return nil, e
		}
		var paths []any
		for _, op := range operations {
			if journal.Blocks(ctx, op, "ci-approve") {
				paths = append(paths, op["operation"])
			}
		}
		return paths, nil
	}
	paths, err := pending()
	if err != nil {
		return nil, err
	}
	if len(paths) > 0 {
		return value.Merge(result, value.Map{"action": "reconcile", "operations": paths}), nil
	}
	pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return nil, err
	}
	p := pin.Pull
	if p.Draft || p.Head != bound["head"] || p.BaseTip != target || bound["target"] != nil && p.Base != bound["base"] {
		return nil, errors.New("merge request requires current non-draft source and target")
	}
	gates, err := github.ForkGates(ctx, r.API, p)
	if err != nil {
		return nil, err
	}
	runs := []any{}
	for _, gate := range gates {
		runs = append(runs, value.Map{"run_id": gate["id"], "attempt": gate["attempt"]})
	}
	result["eligible_runs"] = runs
	result["action"] = "observe-ci"
	if len(gates) > 0 || action == "snapshot" {
		actor, err := github.CurrentAccount(ctx, r.API)
		if err != nil {
			return nil, err
		}
		iteration, err := r.Engine.Config.Effective("dk-workflows:dk-pr-iter", r.Repository, r.Engine.Upstream, nil)
		if err != nil {
			return nil, err
		}
		route, err := Route(p.AuthorID, p.Host, actor, value.List(iteration.Options["personal_accounts"]))
		if err != nil || route != "other_pr" || value.Obj(settings.Options["permissions"])["approve_fork_ci"] != true {
			return nil, errors.New("fork approval requires another author and current review permission")
		}
		result["action"] = "review"
		result["skill"] = incomingOwner
		result["reason"] = "current native incoming review required"
		if ref := value.String(bound["evidence"]); ref != "" && action == "bridge" {
			id, err := r.currentForkReview(ctx, ref, pin, options)
			if err != nil {
				result["reason"] = err.Error()
			} else {
				delete(result, "reason")
				result["action"] = "approve"
				result["skill"] = "dk-workflows:dk-ci-approve"
				result["resume_workflow"] = id
				result["evidence"] = ref
			}
		}
		result["review_options"] = value.Merge(value.Map{}, options)
		if action == "snapshot" {
			evidence, e := r.beginIncomingReview(ctx, Request{ID: "fork-snapshot", Invocation: config.Invocation{Skill: incomingOwner, Required: true, Options: options}, Inputs: value.Map{}})
			if e != nil {
				return nil, e
			}
			if e = evidence.check(ctx); e != nil {
				return nil, e
			}
			result["context_digest"] = evidence.snapshot
		}
	}
	fresh, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return nil, err
	}
	if err = pin.Check(fresh, true, true, true); err != nil {
		return nil, err
	}
	if fresh.Pull.AuthorID != p.AuthorID {
		return nil, errors.New("PR author changed")
	}
	if paths, err = pending(); err != nil || len(paths) != 0 {
		return nil, errors.Join(err, errors.New("publication changed during inspection"))
	}
	return result, nil
}

// An accepted reference only routes the caller to the original live finalizer.
// It cannot turn the bridge into a publisher or substitute for reentry.
func (r *Runtime) currentForkReview(ctx context.Context, ref string, pin github.LifecyclePin, options value.Map) (string, error) {
	id, in, report, err := plugin.ForkReviewReference(ctx, r.Locations, ref, r.Directory, r.Repository, r.PR)
	if err != nil {
		return "", errors.Join(errors.New("restore the original incoming review at its retained checkout"), err)
	}
	p := pin.Pull
	if report["head"] != p.Head || report["base"] != p.Base || report["target"] != p.BaseTip || report["upstream"] != r.Engine.Upstream || options != nil && !value.Equal(value.Merge(value.Map{}, in.Options), options) {
		return "", errors.New("incoming review source, target or invocation changed")
	}
	invocation := config.Invocation{Skill: in.Skill, Instructions: in.Request, Agent: in.Agent, Options: value.Merge(value.Map{}, in.Options), Required: true, Integrations: in.Integrations}
	configured, err := r.Engine.Config.Configured(invocation, r.Repository, r.Engine.Upstream)
	if err != nil {
		return "", err
	}
	evidence, err := r.beginIncomingReview(ctx, Request{ID: id, Invocation: configured, Inputs: in.Inputs, DecisionPolicies: in.SelectedPolicies})
	if err != nil {
		return "", err
	}
	if err = pin.Check(evidence.pin, true, true, true); err != nil {
		return "", err
	}
	if evidence.pin.Pull.AuthorID != p.AuthorID || evidence.snapshot != report["context_digest"] {
		return "", errors.New("incoming review context changed; reassess affected evidence")
	}
	if err = evidence.check(ctx); err != nil {
		return "", err
	}
	return id, nil
}
