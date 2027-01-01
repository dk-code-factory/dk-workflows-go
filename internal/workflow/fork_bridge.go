package workflow

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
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
		if bound["evidence"] != nil {
			result["reason"] = "resume the original incoming review to revalidate retained evidence"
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
