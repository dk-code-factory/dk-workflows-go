package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Approvers resolves a private read-only handoff. A selection never grants
// authority to request reviews.
func (r *Runtime) Approvers(ctx context.Context, head string, options value.Map) (value.Map, error) {
	subject, err := tasks.Identity(r.Repository, r.PR)
	if err != nil || subject["pr"] != r.PR || !publicationSHA.MatchString(head) {
		return nil, errors.New("canonical PR and full captured head required")
	}
	settings, err := r.Engine.Config.Effective(publishSkill, r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return nil, err
	}
	role, err := r.Engine.Config.Behavior("dk-workflows:dk-pr-approvers", "", r.Repository, r.Engine.Upstream, nil, nil)
	if err != nil {
		return nil, err
	}
	override := value.Obj(settings.Options["review_requests"])
	result := value.Map{"pr": r.PR, "head": head, "behavior": role, "sources": settings.Sources, "provenance": settings.Provenance["review_requests"], "complete": false, "blockers": []any{}, "selection": override, "action": "discover", "source": "automatic"}
	blocked := func(err error) (value.Map, error) { result["blockers"] = []any{err.Error()}; return result, err }
	if override != nil {
		result["action"], result["source"], result["evidence"] = "return", "override", value.MustDigest(override)
		result = value.Merge(result, override)
	} else {
		if role.Overridden || role.Sources["append"] != "default" {
			return blocked(errors.New("custom approver behavior requires native assessment"))
		}
		p, err := r.pull(ctx)
		if err != nil {
			return blocked(err)
		}
		if p.Head != head {
			return blocked(errors.New("published head changed"))
		}
		selected, err := github.DiscoverApprovers(ctx, r.API, p, r.Directory)
		if err != nil {
			return blocked(err)
		}
		result = value.Merge(result, selected)
	}
	result["complete"] = true
	result["selection_digest"] = value.MustDigest(result)
	return result, nil
}

func (r *Runtime) verifySelection(ctx context.Context, approved, options value.Map) error {
	selected, err := r.Approvers(ctx, value.String(approved["head"]), options)
	if err != nil {
		return err
	}
	if selected["selection_digest"] != approved["selection_digest"] || !value.Equal(selected["reviewers"], approved["reviewers"]) || !value.Equal(selected["team_reviewers"], approved["team_reviewers"]) {
		return errors.New("review request selection or evidence changed")
	}
	return nil
}

// ApproverHandoff resolves the publisher policy without checking out a
// repository or contacting GitHub. Only live discovery can verify recipients.
func (r *Runtime) ApproverHandoff(head string, options value.Map) (value.Map, error) {
	subject, err := tasks.Identity(r.Repository, r.PR)
	if err != nil || !publicationSHA.MatchString(head) {
		return nil, errors.New("canonical PR and full captured head required")
	}
	repo := value.String(subject["repository"])
	settings, err := r.Engine.Config.Effective(publishSkill, repo, r.Engine.Upstream, options)
	if err != nil {
		return nil, err
	}
	behavior, err := r.Engine.Config.InspectBehavior("dk-workflows:dk-pr-approvers", "default", repo, r.Engine.Upstream, nil, nil, "")
	if err != nil {
		return nil, err
	}
	selection := settings.Options["review_requests"]
	action, source := "discover", "automatic"
	if selection != nil {
		action, source = "return", "override"
	}
	return value.Map{"behavior": behavior, "pr": subject["pr"], "head": head, "action": action, "source": source, "selection": selection, "sources": settings.Sources, "provenance": settings.Provenance["review_requests"]}, nil
}
