package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (r *Runtime) fixReviewEnabled(ctx context.Context, req Request) (bool, error) {
	owner, ok := ctx.Value(suggestionPolicyKey{}).(suggestionPolicy)
	if !ok || owner.Owner != fixOwner || !req.selectedFinalizer || req.Invocation.Skill != publishSkill || req.development == nil || req.Inputs["analysis_only"] == true || req.development.Original.Inputs["analysis_only"] == true {
		return false, errors.New("review request requires selected fix publisher and original development authority")
	}
	groups, settings, err := r.Engine.Config.Plan(fixOwner, "finalizers", r.Repository, r.Engine.Upstream, owner.Options)
	if err != nil {
		return false, err
	}
	for _, group := range groups {
		for _, call := range group {
			if call.Skill == publishSkill && value.Equal(value.Merge(call.Options, value.Map{}), value.Merge(req.Invocation.Options, value.Map{})) && call.Instructions == req.Invocation.Instructions {
				if v, ok := req.development.Original.Inputs["allow_review_requests"]; ok && v != true {
					if v != false {
						return false, errors.New("allow_review_requests must be boolean")
					}
					return false, nil
				}
				if value.Obj(settings.Options["permissions"])["request_review"] != true {
					return false, nil
				}
				return true, servicepolicy.Check(ctx, r.Repository, "request_reviews")
			}
		}
	}
	return false, errors.New("selected review publisher changed")
}

// Only the original caller can replace both recipient lists. A model's
// proposed publication or a sibling stage's inputs cannot select recipients.
func (r *Runtime) fixRecipients(ctx context.Context, req Request, head string) (value.Map, error) {
	if raw, ok := req.development.Original.Inputs["review_recipients"]; ok {
		if value.Obj(raw) == nil {
			return nil, errors.New("explicit review recipients require both lists")
		}
		settings, err := r.Engine.Config.Effective(publishSkill, r.Repository, r.Engine.Upstream, value.Map{"review_requests": raw})
		if err != nil {
			return nil, err
		}
		return value.Merge(value.Obj(settings.Options["review_requests"]), value.Map{"source": "explicit", "pr": r.PR, "head": head}), nil
	}
	child := ciChild(req, req.ID+"/approvers/"+head, "reviewer-selector", req.Invocation.Instructions, value.Map{"pr": r.PR, "head": head, "publisher_options": req.Invocation.Options})
	child.Invocation.Skill = approverSkill
	child.Invocation.Options = value.Map{}
	configured, err := r.Engine.Config.Configured(child.Invocation, r.Repository, r.Engine.Upstream)
	if err != nil {
		return nil, err
	}
	child.Invocation = configured
	out, err := r.Engine.execute(ctx, child, []string{fixOwner, publishSkill})
	if err != nil || !outcomeSatisfied(out) || out.Report["pr"] != r.PR || out.Report["head"] != head || out.Report["complete"] != true {
		return nil, errors.Join(err, errors.New("review selection unavailable for published head"))
	}
	return out.Report, nil
}

func fixReviewPayload(p github.Pull, selection value.Map) value.Map {
	return value.Map{"kind": "request-review", "pr": p.URL, "head": p.Head, "base": p.Base, "target": p.BaseTip,
		"reviewers": selection["reviewers"], "team_reviewers": selection["team_reviewers"], "fix_review": selection}
}

func (r *Runtime) publishFixReviews(ctx context.Context, req Request, p github.Pull) (value.Map, error) {
	enabled, err := r.fixReviewEnabled(ctx, req)
	if err != nil {
		return nil, err
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return nil, err
	}
	ops, err := journal.Operations(r.PR)
	if err != nil {
		return nil, err
	}
	var raw value.Map
	for _, op := range ops {
		a := value.Obj(value.Obj(op["request"])["approved"])
		if a["kind"] != "request-review" {
			continue
		}
		authority := value.Obj(a["publication_authority"])
		if a["fix_review"] != nil && authority["run"] == req.ID && a["head"] == p.Head {
			candidate := fixReviewPayload(p, value.Obj(a["fix_review"]))
			if raw != nil || !enabled || authority["intent"] != value.MustDigest(candidate) {
				return nil, errors.New("retained fix review request requires reconciliation")
			}
			raw = candidate
		} else if journal.Blocks(ctx, op, "request-review") {
			return nil, &publication.Diagnostic{Code: "publication_uncertain", Operation: value.String(op["operation"])}
		}
	}
	if !enabled {
		return nil, nil
	}
	if raw == nil {
		selection, err := r.fixRecipients(ctx, req, p.Head)
		if err != nil {
			return nil, err
		}
		raw = fixReviewPayload(p, selection)
		if len(value.List(raw["reviewers"]))+len(value.List(raw["team_reviewers"])) == 0 {
			return nil, nil
		}
	}
	out, err := r.publishAuthorizedPR(ctx, req, "request-review", raw)
	return value.Obj(out.Report["publication"]), err
}

func (r *Runtime) checkFixReview(ctx context.Context, req Request, a value.Map, prepared bool) error {
	enabled, err := r.fixReviewEnabled(ctx, req)
	if err != nil || !enabled || a["owner_policy"] != fixOwner {
		return errors.Join(err, errors.New("fix review permission or ownership changed"))
	}
	if err := r.requirePublishedFeedbackSource(ctx, req); err != nil {
		return err
	}
	if err := checkDevelopmentStop(ctx, req); err != nil {
		return err
	}
	if !prepared {
		return nil
	}
	return r.verifyFixRecipients(ctx, req, a)
}

func (r *Runtime) verifyFixRecipients(ctx context.Context, req Request, a value.Map) error {
	selected := value.Obj(a["fix_review"])
	head := value.String(a["head"])
	if selected["source"] == "explicit" {
		if req.development.Original.Inputs["review_recipients"] == nil {
			return errors.New("original explicit recipients missing")
		}
		expected, err := r.fixRecipients(ctx, req, head)
		if err != nil || !value.Equal(selected, expected) {
			return errors.Join(err, errors.New("explicit review recipients changed"))
		}
		return nil
	}
	fresh, err := r.discoverApprovers(ctx, head, req.Invocation.Options, config.Invocation{}, true)
	if err != nil {
		return err
	}
	if selected["selection_receipt"] == nil {
		if fresh["selection_digest"] != selected["selection_digest"] || !value.Equal(fresh["reviewers"], a["reviewers"]) || !value.Equal(fresh["team_reviewers"], a["team_reviewers"]) {
			return errors.New("review selection changed")
		}
		return nil
	}
	if fresh["selection_digest"] != selected["candidate_digest"] {
		return errors.New("review candidates changed")
	}
	id := req.ID + "/approvers/" + head + "/selection/" + value.String(selected["candidate_digest"])
	data, err := tasks.ValidateNativeReceiptOutput(ctx, r.Locations, id, value.Obj(selected["selection_receipt"]))
	if err != nil {
		return err
	}
	original, err := DecodeReport(string(data))
	if err != nil || validateRecipients(original, fresh) != nil || !value.Equal(original["reviewers"], a["reviewers"]) || !value.Equal(original["team_reviewers"], a["team_reviewers"]) || !value.Equal(original["reasons"], selected["reasons"]) {
		return errors.New("review recipients differ from original assessment")
	}
	return nil
}
