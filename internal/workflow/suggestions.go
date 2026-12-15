package workflow

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type suggestionPolicyKey struct{}
type suggestionPolicy struct {
	Owner   string
	Options value.Map
}

func (r *Runtime) addressFeedback(ctx context.Context, request Request) (Outcome, error) {
	var attachErr error
	request, attachErr = r.attachDevelopment(ctx, request)
	if attachErr != nil {
		return Outcome{ID: request.ID}, attachErr
	}
	action := value.String(request.Inputs["action"])
	if action == "" {
		return r.Engine.leaf(ctx, request)
	}
	if !strings.HasPrefix(action, "suggestion-") {
		return Outcome{ID: request.ID}, errors.New("unsupported structured feedback action")
	}
	j, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	owner := "dk-workflows:dk-pr-fix"
	var ownerOptions value.Map
	if policy, ok := ctx.Value(suggestionPolicyKey{}).(suggestionPolicy); ok {
		owner, ownerOptions = policy.Owner, policy.Options
	}
	authorize := publication.ConfigAuthorization(r.Engine.Config, owner, r.Repository, r.Engine.Upstream, ownerOptions)
	p := publication.SuggestionPublisher{GitHubPublisher: publication.GitHubPublisher{API: r.API, Authorize: func(ctx context.Context, kind string, approved value.Map) error {
		if err := authorize(ctx, kind, approved); err != nil {
			return err
		}
		if request.DecisionPolicies == nil && request.development == nil {
			return nil
		}
		// The journal invokes current authorization before preparation/dispatch
		// and on recovery. Use its actual reviewed changes, or read the current
		// source for a native replacement/dismissal; input path assertions alone
		// cannot remove a binding gate. Missing path evidence stays conservative.
		var paths []string
		for _, raw := range value.List(approved["changes"]) {
			path := value.String(value.Obj(raw)["path"])
			if path == "" {
				paths = nil
				break
			}
			paths = append(paths, path)
		}
		if len(paths) == 0 {
			snapshot, err := (publication.SuggestionPublisher{GitHubPublisher: publication.GitHubPublisher{API: r.API}}).InspectSuggestion(ctx, r.PR, value.Int(approved["comment_id"]))
			if err != nil {
				return err
			}
			if path := value.String(value.Obj(snapshot["source"])["path"]); path != "" {
				paths = []string{path}
			}
		}
		if err := policies.CheckWriteSources(request.DecisionPolicies, r.policyResolver(), policyWriteContext(request, paths)); err != nil {
			return err
		}
		return checkDevelopmentWrite(ctx, request, paths, true)
	}}, Web: r.Web, Validate: publication.SuggestionCIValidation(r.Engine.Config, r.Repository, r.Engine.Upstream, request.Invocation.Options, request.Validation)}
	result, err := (publication.SuggestionActions{Publisher: p, Journal: j}).Execute(ctx, strings.TrimPrefix(action, "suggestion-"), r.PR, request.Inputs)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if (action == "suggestion-commit" || action == "suggestion-reconcile") && value.Text(value.Obj(result["receipt"])["commit"]) {
		result, err = r.ValidateSuggestion(ctx, result)
	}
	out := complete(request, value.Map{"suggestion": result})
	if result["status"] == "web_session_required" || result["complete"] == false || err != nil {
		out.Complete, out.Report["complete"] = false, false
	}
	return out, err
}

// ValidateSuggestion observes the new published commit through the existing
// exact-head CI controller. The commit receipt survives a failed/cancelled wait;
// reconciling resumes observation without replaying the mutation or its budget.
func (r *Runtime) ValidateSuggestion(ctx context.Context, result value.Map) (value.Map, error) {
	result = value.Clone(result).(value.Map)
	commit := value.String(value.Obj(result["receipt"])["commit"])
	if result["status"] != "verified" || commit == "" {
		return result, errors.New("verified suggestion commit required before CI observation")
	}
	out, err := r.waitCI(ctx, Request{ID: "suggestion-ci", Invocation: config.Invocation{Skill: "dk-workflows:dk-ci"}, Inputs: value.Map{"head": commit}})
	result["validation_result"], result["complete"] = out.Report, err == nil && out.Complete
	if err != nil {
		result["validation_error"] = err.Error()
	}
	return result, err
}
