package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// A successful plan may request a separate publication. Only a controller-
// admitted PR job can take this route, never nested plans or submitted JSON.
func (r *Runtime) serviceDelivery(ctx context.Context, request Request, out Outcome) (Outcome, error) {
	g, ok := servicepolicy.Bound(ctx)
	if !ok || g.Pull().Number == 0 || request.ID != request.policyRoot || request.Inputs["analysis_only"] == true || !outcomeSatisfied(out) {
		return out, nil
	}
	if request.Invocation.Skill != fixOwner && request.Invocation.Skill != incomingOwner {
		return out, nil
	}
	if g.PullURL() != r.PR || g.Incoming() != (request.Invocation.Skill == incomingOwner) {
		return out, errors.New("automatic delivery route changed")
	}
	p, err := g.Current()
	if err != nil {
		return out, err
	}
	settings, err := r.Engine.Config.Effective(request.Invocation.Skill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if err != nil {
		return out, err
	}
	permissions := value.Obj(settings.Options["permissions"])
	merge := value.Obj(permissions["merge_pr"])
	approve := g.Incoming() && p.Permissions["approve_prs"] && p.Permissions["post_review"] && permissions["approve_pr"] == true && permissions["post_review"] == true
	automatic := (p.Merge == "owner_approval" || p.Merge == "repository_rules") && merge["enabled"] == true
	if !approve && !automatic {
		return out, nil
	}
	if len(value.List(out.Report["findings"])) > 0 || fixConcerns(out) {
		return out, errors.New("findings prevent automatic delivery")
	}
	pull, err := r.pull(ctx)
	if err != nil {
		return out, err
	}
	if pull.Draft || pull.Head != g.Pull().Head || pull.BaseTip != g.Pull().Target {
		return out, errors.New("automatic delivery requires current non-draft admission")
	}
	if approve && pull.AuthorID == g.Pull().Actor {
		return out, errors.New("self approval denied")
	}
	payload := value.Map{"pr": pull.URL, "head": pull.Head, "base": pull.Base, "target": pull.BaseTip}
	if approve {
		child := request
		child.ID += "/service-approval"
		result, err := r.publishAuthorizedPR(ctx, child, "post-review", value.Merge(payload, value.Map{"kind": "post-review", "event": "APPROVE", "body": "", "comments": []any{}}))
		if err != nil {
			return out, err
		}
		out.Report["service_approval"] = result.Report
	}
	if !automatic {
		return out, nil
	}
	method := value.String(merge["method"])
	if p.Method != "repository_default" && p.Method != method {
		return out, errors.New("merge method differs from saved workflow authority")
	}
	if err := g.Merge(p.Merge, method); err != nil {
		return out, err
	}
	status, err := github.MergeStatus(ctx, r.API, pull)
	if err != nil {
		return out, err
	}
	if status["mergeQueueEntry"] != nil {
		progress, err := (publication.GitHubPublisher{API: r.API}).QueueProgress(ctx, pull, status)
		if err != nil {
			return out, err
		}
		out.Report["merge_queue"] = progress
		out.Complete, out.State, out.Report["complete"] = false, "blocked", false
		return out, nil
	}
	child := request
	child.ID += "/service-merge"
	result, err := r.publishAuthorizedPR(ctx, child, "merge-pr", value.Merge(payload, value.Map{"kind": "merge-pr", "authorize_merge": true, "method": method, "service_route": p.Merge}))
	if err != nil {
		return out, err
	}
	out.Report["service_merge"] = result.Report
	if value.Obj(value.Obj(result.Report["publication"])["receipt"])["enqueued"] == true {
		out.Complete, out.State, out.Report["complete"] = false, "blocked", false
	}
	return out, nil
}

func (r *Runtime) checkAutomaticGrant(ctx context.Context, request Request, a value.Map) error {
	g, ok := servicepolicy.Bound(ctx)
	if !ok || g.Pull().Number == 0 || g.PullURL() != r.PR || g.Pull().Head != a["head"] || g.Pull().Target != a["target"] || !value.Equal(a["actor_id"], g.Pull().Actor) {
		return errors.New("service publication lost original PR identity")
	}
	settings, err := r.Engine.Config.Effective(config.CanonicalSkill(request.Invocation.Skill), r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if err != nil {
		return err
	}
	permissions := value.Obj(settings.Options["permissions"])
	if a["kind"] == "post-review" {
		if !g.Incoming() || a["event"] != "APPROVE" || permissions["approve_pr"] != true || permissions["post_review"] != true {
			return errors.New("current review workflow denies automatic approval")
		}
		return servicepolicy.Check(ctx, r.Repository, "approve_prs", "post_review")
	}
	merge := value.Obj(permissions["merge_pr"])
	if merge["enabled"] != true || merge["method"] != a["method"] {
		return errors.New("automatic merge workflow permission changed")
	}
	return g.Merge(value.String(a["service_route"]), value.String(a["method"]))
}
