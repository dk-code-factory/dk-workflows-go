package workflow

import (
	"context"
	"errors"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const approverSkill = "dk-workflows:dk-pr-approvers"

// Approvers resolves a private read-only handoff. A selection never grants
// authority to request reviews.
func (r *Runtime) Approvers(ctx context.Context, head string, options value.Map) (value.Map, error) {
	return r.discoverApprovers(ctx, head, options, config.Invocation{}, false)
}

func (r *Runtime) discoverApprovers(ctx context.Context, head string, options value.Map, call config.Invocation, managed bool) (value.Map, error) {
	subject, err := tasks.Identity(r.Repository, r.PR)
	if err != nil || subject["pr"] != r.PR || !publicationSHA.MatchString(head) {
		return nil, errors.New("canonical PR and full captured head required")
	}
	settings, err := r.Engine.Config.Effective(publishSkill, r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return nil, err
	}
	role, err := r.Engine.Config.Behavior(approverSkill, "", r.Repository, r.Engine.Upstream, call.Behavior, call.Options)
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
		if !managed && (role.Overridden || role.Sources["append"] != "default") {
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

func validateRecipients(report, candidates value.Map) error {
	if report["complete"] != true || len(value.List(report["evidence"])) == 0 || value.List(report["findings"]) == nil || len(value.List(report["findings"])) != 0 {
		return errors.New("reviewer selection requires complete evidence and no findings")
	}
	reasons := value.Obj(report["reasons"])
	seen := map[string]bool{}
	for _, field := range []string{"reviewers", "team_reviewers"} {
		names := value.List(report[field])
		if names == nil {
			return errors.New("both recipient lists required")
		}
		for _, raw := range names {
			name := value.String(raw)
			if name == "" || !slices.Contains(value.List(candidates[field]), any(name)) {
				return errors.New("unverified review recipient")
			}
			if field == "team_reviewers" {
				name = "team:" + name
			}
			if seen[name] || !value.Text(reasons[name]) {
				return errors.New("duplicate or unexplained review recipient")
			}
			seen[name] = true
		}
	}
	if len(seen) == 0 {
		if !value.Text(reasons["none"]) {
			return errors.New("empty selection needs a reason")
		}
		seen["none"] = true
	}
	if len(seen) != len(reasons) {
		return errors.New("unexpected selection reason")
	}
	return nil
}

func (r *Runtime) selectApprovers(ctx context.Context, req Request) (Outcome, error) {
	head := value.String(req.Inputs["head"])
	opts := value.Obj(req.Inputs["publisher_options"])
	if raw, ok := req.Inputs["publisher_options"]; ok && opts == nil && raw != nil || req.Inputs["pr"] != nil && req.Inputs["pr"] != r.PR {
		return Outcome{ID: req.ID}, errors.New("invalid publisher options or mismatched PR")
	}
	discover := func() (value.Map, error) { return r.discoverApprovers(ctx, head, opts, req.Invocation, true) }
	candidates, err := discover()
	if err != nil {
		return Outcome{ID: req.ID, Report: candidates}, err
	}
	behavior := value.Obj(candidates["behavior"])
	if candidates["source"] == "override" || behavior["overridden"] == false && value.Obj(behavior["sources"])["append"] == "default" && !value.Text(req.Invocation.Instructions) {
		return complete(req, candidates), nil
	}
	instruction := value.String(behavior["effective"]) + "\n\n" + req.Invocation.Instructions + `
Return complete, checklist, evidence, empty findings and both reviewers and team_reviewers arrays using only exact eligible names in the supplied lists. Give a nonempty explanation for each in reasons keyed by username or team:slug, or only none for an empty selection. Report unresolved constraints as incomplete. Never edit or publish.`
	child := ciChild(req, req.ID+"/selection/"+value.String(candidates["selection_digest"]), "reviewer", instruction, value.Map{"candidates": value.Clone(candidates)})
	child.Validate = func(report value.Map) error { return validateRecipients(report, candidates) }
	out, err := r.verifiedReadOnlyPass(ctx, child, approverSkill, "reviewers", "team_reviewers", "reasons")
	if err == nil {
		var fresh value.Map
		fresh, err = discover()
		if err == nil && fresh["selection_digest"] != candidates["selection_digest"] {
			err = errors.New("review eligibility or configuration changed during selection")
		}
	}
	if err != nil {
		return Outcome{ID: req.ID, Report: value.Map{"complete": false, "blockers": []any{err.Error()}}}, err
	}
	candidates["candidate_digest"] = candidates["selection_digest"]
	delete(candidates, "selection_digest")
	candidates["recipient_sources"] = candidates["reasons"]
	for _, field := range []string{"reviewers", "team_reviewers", "reasons"} {
		candidates[field] = out.Report[field]
	}
	candidates["selection_receipt"] = out.NativeEvidence
	candidates["selection_digest"] = value.MustDigest(candidates)
	return complete(req, candidates), nil
}
