package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const incomingReviewSkill = "dk-workflows:dk-pr-review"
const configuredReviewersSkill = "dk-workflows:dk-pr-reviewers-run"

// mergeReviewSource binds the review to the exact repository and PR state a
// reviewer can inspect. GitHub's merge/review decision is a separate gate.
func (r *Runtime) mergeReviewSource(ctx context.Context, request Request, approved value.Map, reviewers []config.Invocation) (string, error) {
	pin, err := r.ObserveBoundary(ctx, "publication")
	if err != nil {
		return "", err
	}
	pull := pin.Pull
	if pull.Draft || pull.Head != approved["head"] || pull.Base != approved["base"] || pull.BaseTip != approved["target"] {
		return "", errors.New("merge review requires the exact current non-draft PR head, base and target")
	}
	head, err := tasks.Git(ctx, r.Directory, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != pull.Head {
		return "", errors.New("merge review requires a checkout of the current PR head")
	}
	status, err := tasks.Git(ctx, r.Directory, "status", "--porcelain", "--untracked-files=all")
	if err != nil || len(status) != 0 {
		return "", errors.New("merge review requires a clean pinned checkout")
	}
	source, err := tasks.ContinuationResourceContext(ctx, r.Directory)
	if err != nil {
		return "", err
	}
	feedback, err := r.feedback(ctx, request)
	if err != nil {
		return "", err
	}
	if _, bound := servicepolicy.Bound(ctx); bound {
		state, err := github.ReviewState(pull, value.Obj(feedback.Report["conversation"]))
		if err != nil || !state.Clear() {
			return "", errors.Join(err, errors.New("approval or merge blocked by unresolved feedback"))
		}
	}
	setup, err := r.RefreshSetupContext(ctx, request)
	if err != nil {
		return "", err
	}
	configured := make([]any, 0, len(reviewers))
	for _, invocation := range reviewers {
		resolved, err := r.reviewConfiguration(invocation, 0)
		if err != nil {
			return "", err
		}
		configured = append(configured, resolved)
	}
	return value.MustDigest(value.Map{"head": pull.Head, "base": pull.Base, "target": pull.BaseTip,
		"title": pull.Title, "body": pull.Body, "checkout": source, "discussion": feedback.Report,
		"setup": setup.Inputs["repository_setup"], "reviewers": configured}), nil
}

func (r *Runtime) mergeReviewers() ([]config.Invocation, error) {
	// Select the same configured reviewer stages as incoming review, excluding
	// publication, approval and other side-effect stages from this read-only proof.
	groups, review, err := r.Engine.Config.Plan(incomingReviewSkill, "tasks", r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return nil, err
	}
	var stages []config.Invocation
	ordinary := 0
	for _, group := range groups {
		for _, call := range group {
			if call.Skill == configuredReviewersSkill {
				selected, settings, err := r.Engine.Config.Plan(call.Skill, "reviewers", r.Repository, r.Engine.Upstream, call.Options)
				if err != nil {
					return nil, err
				}
				for _, group := range selected {
					ordinary += len(group)
				}
				// Incoming review adds simplification to the first reviewer stage.
				// Pin it as a read-only leaf so it participates in the same proof.
				simplification := value.Obj(review.Options["simplification"])
				if len(stages) == 0 && simplification["enabled"] == true {
					selected, err = r.withMergeSimplification(selected, simplification)
					if err != nil {
						return nil, err
					}
				}
				pinned := make([]any, 0, len(selected))
				for _, batch := range selected {
					group := make([]any, 0, len(batch))
					for _, reviewer := range batch {
						if err := validateMergeReviewer(r.Engine, reviewer); err != nil {
							return nil, err
						}
						// The engine's reviewer broker consumes the validated
						// calls even if a saved plan changes during dispatch.
						reviewer.Role = "reviewer"
						reviewer.Instructions += " Review the pinned published source for merge. Report all findings and blockers. Do not edit, approve, or publish."
						group = append(group, value.Clone(reviewer))
					}
					pinned = append(pinned, group)
				}
				call.Options = value.Merge(settings.Options, value.Map{"reviewers": pinned})
				stages = append(stages, call)
			}
		}
	}
	if ordinary == 0 {
		return nil, errors.New("approval and merge require configured current-head reviewer coverage")
	}
	return stages, nil
}

func (r *Runtime) withMergeSimplification(groups [][]config.Invocation, policy value.Map) ([][]config.Invocation, error) {
	extra, err := r.Engine.Config.SimplificationReviewer(policy, r.Repository, r.Engine.Upstream)
	if err != nil {
		return nil, err
	}
	extra, err = reviewerInvocation(extra)
	if err != nil {
		return nil, err
	}
	// A matching configured occurrence must receive the parent contract once.
	// Compare the original invocation before adding governing instructions.
	selected, err := config.ParseInvocation(policy["reviewer"])
	if err != nil {
		return nil, err
	}
	selected, err = r.Engine.Config.Configured(selected, r.Repository, r.Engine.Upstream)
	if err != nil {
		return nil, err
	}
	selected.Role = "reviewer"
	for _, group := range groups {
		for n, reviewer := range group {
			reviewer, err = reviewerInvocation(reviewer)
			if err != nil {
				return nil, err
			}
			if value.Equal(extra, reviewer) || value.Equal(selected, reviewer) {
				group[n] = extra
				return groups, nil
			}
		}
	}
	return append(groups, []config.Invocation{extra}), nil
}

func validateMergeReviewer(engine *Engine, reviewer config.Invocation) error {
	if _, err := reviewerInvocation(reviewer); err != nil {
		return err
	}
	if engine.Handlers[reviewer.Skill] != nil || controlled[reviewer.Skill] || isComposite(reviewer.Skill) {
		return fmt.Errorf("merge review cannot dispatch controller or publication skill %s", reviewer.Skill)
	}
	return nil
}

func (r *Runtime) cleanMergeReview(ctx context.Context, request Request, approved value.Map) (value.Map, error) {
	_, managed := r.Engine.Worker.(*ManagedWorker)
	if !managed {
		return nil, errors.New("merge requires controller-owned native review and independent verification evidence")
	}
	reviewers, err := r.mergeReviewers()
	if err != nil {
		return nil, err
	}
	source, err := r.mergeReviewSource(ctx, request, approved, reviewers)
	if err != nil {
		return nil, err
	}
	ancestors, _ := ctx.Value(invocationAncestorsKey{}).([]string)
	review := request
	review.ID += "/merge-review"
	review.Binding = nil
	review.Inputs = value.Map{"pr": r.PR, "head": approved["head"], "base": approved["base"], "target": approved["target"], "merge_review_source": source, "analysis_only": true}
	review.controllerEvidence = nil
	results := make([]Outcome, 0, len(reviewers))
	for i, invocation := range reviewers {
		child := review
		child.ID += fmt.Sprintf("/%d", i)
		child.Invocation = invocation
		if err := r.Engine.Preflight(child); err != nil {
			return nil, err
		}
		out, err := r.Engine.execute(ctx, child, ancestors)
		if err != nil {
			return nil, err
		}
		results = append(results, out)
	}
	if err := cleanIncomingReview(results); err != nil {
		return nil, fmt.Errorf("merge review: %w", err)
	}
	digest := value.MustDigest(dependencyOutcomes(results))
	verification := review.withControllerEvidence("review_results", dependencyOutcomes(results))
	verification.ID += "/verify"
	verification.Invocation = config.Invocation{Required: true, Instructions: "Independently verify that the supplied clean review results establish complete merge review for the pinned PR, head, base and target. Check the actual diff and governing sources yourself. Return complete, verified, review_digest, findings, and blockers. Do not edit, approve, or publish.", Agent: request.Invocation.Agent}
	verification.Role = "reviewer"
	verification.Inputs["review_digest"] = digest
	verification.Checklist = tasks.CompletionChecklist()
	out, err := r.Engine.execute(ctx, verification, ancestors)
	if err != nil || !outcomeSatisfied(out) || len(out.NativeEvidence) == 0 ||
		out.Report["verified"] != true || out.Report["review_digest"] != digest ||
		!value.Equal(out.Report["findings"], []any{}) || !value.Equal(out.Report["blockers"], []any{}) {
		return nil, errors.Join(err, errors.New("merge requires independent native verification of the current clean review"))
	}
	currentReviewers, err := r.mergeReviewers()
	if err != nil {
		return nil, err
	}
	fresh, err := r.mergeReviewSource(ctx, request, approved, currentReviewers)
	if err != nil || fresh != source {
		return nil, errors.Join(err, errors.New("merge review source changed before verification acceptance"))
	}
	return value.Map{"source": source, "review": digest, "verification": value.MustDigest(out.NativeEvidence)}, nil
}
