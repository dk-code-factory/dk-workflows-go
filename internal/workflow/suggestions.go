package workflow

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"strings"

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
	if r.Workspace != nil && r.PR != "" {
		if _, err := r.ReconcileExternal(ctx, "publication", request); err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	action := value.String(request.Inputs["action"])
	if action == "" {
		if _, managed := r.Engine.Worker.(*ManagedWorker); managed && r.Workspace != nil && r.Engine.Lifecycle != nil {
			return r.addressManagedFeedback(ctx, request, false)
		}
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
		snapshot, err := (publication.SuggestionPublisher{GitHubPublisher: publication.GitHubPublisher{API: r.API}}).InspectSuggestion(ctx, r.PR, value.Int(approved["comment_id"]))
		if err != nil {
			return err
		}
		if len(paths) == 0 {
			if path := value.String(value.Obj(snapshot["source"])["path"]); path != "" {
				paths = []string{path}
			}
		}
		head := value.String(approved["head"])
		if head == "" {
			head = value.String(snapshot["head"])
		}
		message := value.String(approved["message"])
		if kind == "commit-suggestion" {
			trailer := "Suggestion: " + value.String(value.Obj(snapshot["source"])["url"])
			if !strings.Contains(message, trailer) {
				message = strings.TrimRight(message, "\n") + "\n\n" + trailer
			}
		}

		changes := []policies.Change(nil)
		if len(value.List(approved["changes"])) > 0 {
			changes = []policies.Change{}
			for _, raw := range value.List(approved["changes"]) {
				change := value.Obj(raw)
				changes = append(changes, policies.Change{Path: value.String(change["path"]), Kind: "modify", Before: suggestionBeforeIdentity(change, head), After: value.Hash([]byte(value.String(change["after"]))), BeforeMode: 0644, AfterMode: 0644})
			}
		}
		dismissalReason := approved["dismissal_reason"]
		if kind == "dismiss-suggestion" && dismissalReason == nil {
			dismissalReason = "WONT_FIX"
		}
		candidate := request
		gateSnapshot := snapshot
		if kind == "commit-suggestion" {
			// Permission covers the proposed transition from the reviewed head.
			// The journal/adapter separately checks the live expectedHeadOid
			// before send and its exact observed commit receipt afterward. The
			// expected head advance must not itself manufacture another permit.
			// GitHub can move the diff anchor after the commit. Pin the
			// original digest and keep checking the same live prose as the adapter.
			source := value.Obj(snapshot["source"])
			prose := value.Map{}
			for _, key := range []string{"url", "author", "body", "updated_at", "path"} {
				prose[key] = source[key]
			}
			gateSnapshot = value.Merge(snapshot, value.Map{"head": head, "source_hash": approved["source_hash"]})
			gateSnapshot["source"] = prose
		}
		candidate.Inputs = value.Map{"head": head, "source_hash": approved["source_hash"], "source": value.MustDigest(gateSnapshot), "reason": approved["reason"], "dismissal_reason": dismissalReason, "note": approved["note"], "message": message, "changes": changes, "kind": kind, "comment_id": approved["comment_id"]}
		for _, key := range []string{"repository_decisions", "decision_scope"} {
			if consumed, exists := request.Inputs[key]; exists {
				candidate.Inputs[key] = consumed
			}
		}
		candidate = r.bindActionGate(candidate, ctx)
		boundaries := []string{"publication"}
		if kind == "commit-suggestion" {
			boundaries = []string{"commit", "push"}
		}
		var gates error
		for _, boundary := range boundaries {
			if err := checkDecisionAction(ctx, candidate, paths, policies.Action{Boundary: boundary, Changes: changes, Evidence: value.MustDigest(candidate.Inputs)}); err != nil {
				gates = errors.Join(gates, err)
			}
		}
		return gates
	}}, Web: r.Web, Validate: publication.SuggestionCIValidation(r.Engine.Config, r.Repository, r.Engine.Upstream, request.Invocation.Options, request.Validation)}
	result, err := (publication.SuggestionActions{Publisher: p, Journal: j}).Execute(ctx, strings.TrimPrefix(action, "suggestion-"), r.PR, request.Inputs)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if (action == "suggestion-commit" || action == "suggestion-reconcile") && value.Text(value.Obj(result["receipt"])["commit"]) {
		result, err = r.validateSuggestion(ctx, request, result)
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
	return r.validateSuggestion(ctx, Request{}, result)
}

func (r *Runtime) validateSuggestion(ctx context.Context, parent Request, result value.Map) (value.Map, error) {
	result = value.Clone(result).(value.Map)
	commit := value.String(value.Obj(result["receipt"])["commit"])
	if result["status"] != "verified" || commit == "" {
		return result, errors.New("verified suggestion commit required before CI observation")
	}
	out, err := r.waitCI(ctx, suggestionCIRequest(parent, commit))
	result["validation_result"], result["complete"] = out.Report, err == nil && out.Complete
	if err != nil {
		result["validation_error"] = err.Error()
	}
	return result, err
}

func suggestionCIRequest(parent Request, commit string) Request {
	child := ciChild(parent, "suggestion-ci", "validation-controller", "", value.Map{"head": commit})
	child.Invocation.Skill = "dk-workflows:dk-ci"
	child.development = parent.development
	return child
}

// Normalize raw and retained changes to the same immutable Git-blob identity.
// The publication adapter independently verifies these pinned original bytes.
func suggestionBeforeIdentity(change value.Map, head string) string {
	blob := value.String(change["before_blob"])
	if before, ok := change["before"].(string); ok {
		blob = fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("blob %d%c%s", len(before), 0, before))))
	}
	if blob == "" {
		return value.Hash([]byte(head + ":" + value.String(change["path"])))
	}
	return value.Hash([]byte("git-blob:" + blob))
}
