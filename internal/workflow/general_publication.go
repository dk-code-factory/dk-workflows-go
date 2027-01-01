package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const publishSkill = "dk-workflows:dk-pr-publish"
const postReviewSkill = "dk-workflows:dk-pr-review-post"

var publicationSHA = regexp.MustCompile(`^[a-f0-9]{40}$`)

func explicitPublicationPayload(pr string, raw value.Map) (string, error) {
	kind := value.String(raw["kind"])
	var specific []string
	switch kind {
	case "push":
		specific = []string{"branch", "commit", "tree", "create_branch", "authorize_push"}
		if _, ok := raw["create_branch"].(bool); !ok || raw["authorize_push"] != true || !value.Text(raw["branch"]) || !publicationSHA.MatchString(value.String(raw["commit"])) || !publicationSHA.MatchString(value.String(raw["tree"])) {
			return "", errors.New("push requires explicit approval, branch, creation mode, full commit and tree")
		}
	case "partition-pr":
		specific = []string{"proposal", "plan_digest", "authorize_partition"}
		if raw["authorize_partition"] != true || value.Obj(raw["proposal"]) == nil || !value.Text(raw["plan_digest"]) {
			return "", errors.New("partition requires explicit approval of a concrete plan")
		}
	case "create-draft-pr":
		specific = []string{"head_branch", "base_branch", "branch_sha", "base_sha", "title", "body"}
	case "edit-pr":
		specific = []string{"fields", "description_context", "decision_edit"}
		if _, ok := raw["decision_edit"]; ok && (value.Obj(raw["decision_edit"]) == nil || !value.Text(raw["description_context"])) {
			return "", errors.New("decision publication requires a bounded edit and description context")
		}
		if d, ok := raw["description_context"]; ok && !value.Text(d) {
			return "", errors.New("description context required")
		}
	case "reply-comment":
		specific = []string{"body"}
	case "reply-inline":
		specific = []string{"body", "parent"}
	case "resolve-thread":
		specific = []string{"thread", "parent", "answer_operation"}
	case "request-review":
		specific = []string{"reviewers", "team_reviewers", "selection_digest"}
		if d, ok := raw["selection_digest"]; ok && !value.Text(d) {
			return "", errors.New("selection digest required")
		}
	case "post-review":
		specific = []string{"body", "event", "comments"}
	case "merge-pr":
		specific = []string{"authorize_merge", "method"}
		if raw["authorize_merge"] != true {
			return "", errors.New("merge requires separate explicit authorization for the reviewed PR")
		}
	default:
		return "", errors.New("supported explicit publication kind required")
	}
	if (kind == "reply-inline" || kind == "reply-comment") && raw["replaces"] != nil {
		if !value.Text(raw["replaces"]) || !value.Text(raw["authorization"]) || !value.Text(raw["reply_disposition"]) || value.Obj(raw["source"]) == nil {
			return "", errors.New("explicit replacement authorization, source and disposition required")
		}
		specific = append(specific, "replaces", "authorization", "reply_disposition", "source")
	}
	allowed := map[string]bool{"kind": true, "pr": true, "head": true, "base": true, "target": true}
	for _, key := range specific {
		allowed[key] = true
	}
	for key := range raw {
		if !allowed[key] {
			return "", fmt.Errorf("unsupported explicit publication field %q", key)
		}
	}
	if pr == "" || raw["pr"] != pr {
		return "", errors.New("publication requires the exact accepted PR")
	}
	for _, key := range []string{"head", "base", "target"} {
		if !publicationSHA.MatchString(value.String(raw[key])) {
			return "", fmt.Errorf("publication requires full reviewed %s SHA", key)
		}
	}
	return kind, nil
}

func (r *Runtime) publishPR(ctx context.Context, request Request) (Outcome, error) {
	if request.incomingParent != nil {
		return r.incomingPublication(ctx, request)
	}
	if request.Inputs["publication"] == nil && request.Invocation.Skill == publishSkill {
		return r.publishFeedback(ctx, request)
	}
	ancestors, _ := ctx.Value(invocationAncestorsKey{}).([]string)
	if len(ancestors) != 1 || request.ID != request.policyRoot || r.Engine.Lifecycle == nil || request.selectedFinalizer || request.Inputs["analysis_only"] == true {
		return Outcome{ID: request.ID}, errors.New("standalone publication requires an original explicit workflow request")
	}
	original, err := plugin.RetainedPublicationAdmissionContext(ctx, r.Locations, request.ID, r.Directory)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if original.ManagedWorkspace && r.Workspace == nil {
		return Outcome{ID: request.ID}, errors.New("standalone publication requires its managed workspace")
	}
	raw := value.Obj(request.Inputs["publication"])
	if original.PR != r.PR || original.Skill != request.Invocation.Skill || original.Request != request.Invocation.Instructions ||
		!value.Text(original.Request) || original.Inputs["analysis_only"] == true || !value.Equal(raw, original.Inputs["publication"]) ||
		!value.Equal(value.Merge(original.Options, value.Map{}), value.Merge(request.Invocation.Options, value.Map{})) {
		return Outcome{ID: request.ID}, errors.New("explicit publication authority differs from the original workflow request")
	}
	kind, err := explicitPublicationPayload(r.PR, raw)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if original.Skill == postReviewSkill && kind != "post-review" {
		return Outcome{ID: request.ID}, errors.New("the review-post entry accepts only an explicit post-review payload")
	}
	return r.publishAuthorizedPR(ctx, request, kind, raw)
}
func (r *Runtime) publishAuthorizedPR(ctx context.Context, request Request, kind string, raw value.Map) (Outcome, error) {
	automatic := request.Invocation.Skill == fixOwner || request.Invocation.Skill == incomingOwner
	request, err := r.attachDevelopment(ctx, request)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if kind == "push" {
		return r.publishBranch(ctx, request, raw, journal)
	}
	if kind == "partition-pr" {
		return r.publishPartition(ctx, request, raw, journal)
	}
	authority := value.Map{"run": request.ID, "intent": value.MustDigest(raw)}
	adapter := publication.GitHubPublisher{API: r.API, Directory: r.Directory, ReplyJournal: &journal}
	operations, err := journal.Operations(r.PR)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	var operation value.Map
	for _, row := range operations {
		approved := value.Obj(value.Obj(row["request"])["approved"])
		if automatic && kind == "merge-pr" && approved["kind"] == "merge-pr" && approved["head"] == raw["head"] && value.Obj(row["receipt"])["enqueued"] == true && !value.Equal(approved["publication_authority"], authority) {
			return Outcome{ID: request.ID}, errors.New("prior enqueue for this head needs reconciliation before another submission")
		}
		if value.Equal(approved["publication_authority"], authority) {
			if operation != nil {
				return Outcome{ID: request.ID}, errors.New("duplicate retained operations for the original publication")
			}
			operation = row
		}
	}
	if operation == nil {
		for _, row := range operations {
			if !automatic && kind == "merge-pr" && row["status"] == "pending" && value.Obj(row["request"])["kind"] == "ci-approve" {
				if _, err := journal.Execute(ctx, value.String(row["operation"]), publication.ForkCI{API: r.API, ReconcileOnly: true}, true); err != nil {
					return Outcome{ID: request.ID, Report: value.Map{"publication_operation": row["operation"]}}, err
				}
				continue
			}
			if journal.Blocks(ctx, row, kind) {
				return Outcome{ID: request.ID}, &publication.Diagnostic{Code: "publication_uncertain", Operation: value.String(row["operation"])}
			}
		}
	}
	approved := value.Merge(raw, value.Map{"publication_authority": authority})
	if operation != nil {
		approved = value.Obj(value.Obj(operation["request"])["approved"])
	}
	if kind == "merge-pr" && approved["method"] == nil {
		settings, err := r.Engine.Config.Effective(publishSkill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		approved["method"] = settings.Options["default_merge_method"]
	}

	// Resolve routing from current numeric identities. Retain only the access
	// proof digest in the intent, then re-read it in the journal's checks.
	var owner string
	if operation == nil {
		access, err := adapter.ExplicitAccess(ctx, approved, false)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		owner, err = r.publicationOwner(access)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		approved["access_proof"], approved["owner_policy"], approved["actor_id"] = value.MustDigest(access), owner, access["actor"]
		if kind == "merge-pr" && !automatic {
			if err = r.checkPublicationAction(ctx, request, approved, access); err != nil {
				return Outcome{ID: request.ID}, err
			}
			if err = r.directMergeCI(ctx, request, approved); err != nil {
				return Outcome{ID: request.ID, State: "blocked"}, err
			}
		}
	} else {
		owner = value.String(approved["owner_policy"])
	}
	needsCleanReview := kind == "merge-pr" || kind == "post-review" && raw["event"] == "APPROVE"
	adapter.Authorize = publication.ConfigAuthorization(r.Engine.Config, owner, r.Repository, r.Engine.Upstream, nil)
	adapter.Guard = func(call context.Context, operation value.Map, verified bool) error {
		record := value.Obj(operation["request"])
		a := value.Obj(record["approved"])
		if automatic {
			if err := r.checkAutomaticGrant(call, request, a); err != nil {
				return err
			}
		}
		if !value.Equal(a["publication_authority"], authority) || a["kind"] != kind ||
			!publicationPayloadMatches(raw, a) {
			return errors.New("journaled payload differs from authorized publication")
		}
		if kind == "request-review" && request.selectedFinalizer {
			if err := r.checkFixReview(call, request, a, operation["status"] == "prepared"); err != nil {
				return err
			}
		}
		if kind == "request-review" && a["selection_digest"] != nil && operation["status"] == "prepared" {
			if err := r.verifySelection(call, a, request.Invocation.Options); err != nil {
				return err
			}
		}
		access, err := adapter.ExplicitAccess(call, a, verified && kind == "merge-pr")
		if err != nil {
			return err
		}
		currentOwner, err := r.publicationOwner(access)
		if err != nil || owner != currentOwner || !value.Equal(a["actor_id"], access["actor"]) || a["access_proof"] != value.MustDigest(access) {
			return errors.Join(err, errors.New("publication actor, policy owner or source access changed"))
		}
		if !verified || kind != "merge-pr" {
			pin, err := r.ObserveBoundary(call, "publication")
			if err != nil {
				return err
			}
			if kind == "edit-pr" && !verified && a["description_context"] != nil && a["description_context"] != descriptionContext(pin.Pull) {
				return errors.New("PR metadata changed after drafting")
			}
			if kind == "edit-pr" && !verified && a["decision_edit"] != nil {
				if err := r.checkDecisionEdit(call, pin.Pull, a); err != nil {
					return err
				}
			}
			if pin.Pull.Head != a["head"] || pin.Pull.Base != a["base"] || pin.Pull.BaseTip != a["target"] {
				return errors.New("reviewed PR head, base or target changed before publication")
			}
		}
		if needsCleanReview {
			proof := value.Obj(value.Obj(record["expected"])["clean_review"])
			if !value.Text(proof["source"]) || !value.Text(proof["review"]) || !value.Text(proof["verification"]) {
				return errors.New("retained current clean review and independent verification required for approval or merge")
			}
			if !verified {
				reviewers, err := r.mergeReviewers()
				if err != nil {
					return err
				}
				current, err := r.mergeReviewSource(call, request, a, reviewers)
				if err != nil || proof["source"] != current {
					return errors.Join(err, errors.New("merge review source changed; refresh the affected review evidence"))
				}
			}
		}
		return r.checkPublicationAction(call, request, a, access)
	}
	if operation == nil {
		expected, a, err := adapter.Prepare(ctx, approved)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		if needsCleanReview {
			expected["clean_review"], err = r.cleanMergeReview(ctx, request, a)
			if err != nil {
				return Outcome{ID: request.ID}, err
			}
		}
		operation, err = journal.Prepare(ctx, kind, r.PR, expected, a)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
	} else if needsCleanReview && operation["status"] == "prepared" {
		expected := value.Obj(value.Obj(operation["request"])["expected"])
		current, err := r.cleanMergeReview(ctx, request, approved)
		if err != nil || !value.Equal(expected["clean_review"], current) {
			return Outcome{ID: request.ID, Report: value.Map{"publication_operation": operation["operation"]}}, errors.Join(err, errors.New("retained merge review and verification no longer match"))
		}
	}
	path := value.String(operation["operation"])
	receipt, err := journal.Execute(ctx, path, adapter, operation["status"] != "prepared")
	if err != nil {
		return Outcome{ID: request.ID, Report: value.Map{"publication_operation": path}}, err
	}
	if kind == "request-review" && receipt["status"] == "disposed" {
		return complete(request, value.Map{"publication": receipt}), nil
	}
	if receipt["status"] != "verified" {
		return Outcome{ID: request.ID, Report: value.Map{"publication_operation": path}}, errors.New("publication was not dispatched; a fresh explicit request is required")
	}
	return complete(request, value.Map{"publication": receipt, "residual_race": "GitHub cannot atomically bind PR, base and permission to every mutation. The journal retains the observed effect separately from current prerequisite checks."}), nil
}

func publicationPayloadMatches(raw, approved value.Map) bool {
	// Mirror Prepare's optional defaults without changing the retained intent.
	raw = maps.Clone(raw)
	switch raw["kind"] {
	case "merge-pr":
		if raw["method"] == nil {
			delete(raw, "method")
		}
	case "post-review":
		for _, key := range []string{"body", "event"} {
			if raw[key] == nil {
				delete(raw, key)
			}
		}
	}
	for key, wanted := range raw {
		if !value.Equal(approved[key], wanted) {
			return false
		}
	}
	for key, item := range approved {
		if _, supplied := raw[key]; supplied {
			continue
		}
		switch key {
		case "publication_authority", "access_proof", "owner_policy", "actor", "actor_id", "existing_reply", "existing_review":
		case "method":
			if raw["kind"] != "merge-pr" || item != "merge" && item != "squash" {
				return false
			}
		case "event":
			if raw["kind"] != "post-review" || item != "COMMENT" {
				return false
			}
		case "body":
			if raw["kind"] != "post-review" || item != "" {
				return false
			}
		case "reviewers", "team_reviewers":
			if raw["kind"] != "request-review" || !value.Equal(item, []any{}) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (r *Runtime) publicationOwner(access value.Map) (string, error) {
	settings, err := r.Engine.Config.Effective("dk-workflows:dk-pr-iter", r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return "", err
	}
	host, _, _ := strings.Cut(r.Repository, "/")
	route, err := Route(value.Int(access["author"]), host, value.Int(access["actor"]), value.List(settings.Options["personal_accounts"]))
	if err != nil {
		return "", err
	}
	if route == "own_pr" {
		return "dk-workflows:dk-pr-fix", nil
	}
	return "dk-workflows:dk-pr-review", nil
}

func (r *Runtime) checkPublicationAction(ctx context.Context, request Request, approved, access value.Map) error {
	action := policies.Action{Boundary: "publication", Paths: []string{}, Evidence: value.MustDigest(approved)}
	if approved["kind"] == "push" {
		action.Boundary = "push"
	}
	if path := value.String(access["path"]); path != "" {
		action.Paths = append(action.Paths, path)
	}
	for _, raw := range value.List(approved["comments"]) {
		action.Paths = append(action.Paths, value.String(value.Obj(raw)["path"]))
	}
	if (approved["kind"] == "merge-pr" || approved["kind"] == "partition-pr" || approved["kind"] == "create-draft-pr" || approved["kind"] == "push") && (request.DecisionPolicies != nil || request.development != nil) {
		target, head := value.String(approved["target"]), value.String(approved["head"])
		if approved["kind"] == "create-draft-pr" {
			target, head = value.String(approved["base_sha"]), value.String(approved["branch_sha"])
		}
		if approved["kind"] == "push" {
			target, head = value.String(approved["head"]), value.String(approved["commit"])
			if approved["create_branch"] == true {
				target = value.String(approved["target"])
			}
		}
		changes, err := gitstate.MergePublicationChanges(ctx, r.Directory, target, head)
		if err != nil {
			return err
		}
		action.Changes = []policies.Change{}
		for _, delta := range changes {
			if change, changed := integrationPolicyChange(delta); changed {
				action.Changes = append(action.Changes, change)
			}
		}
		action.Changes = commitRenameChanges(action.Changes)
		for _, change := range action.Changes {
			action.Paths = append(action.Paths, change.Endpoints()...)
		}
	}
	// Use the observed paths, never a caller-supplied scope. The retained
	// payload and exact action still participate in existing decision proofs.
	candidate := request
	candidate.Binding = &StageBinding{Paths: &action.Paths}
	candidate.Inputs = value.Merge(request.Inputs, value.Map{"publication": approved})
	return r.CheckDecisionAction(ctx, candidate, action)
}

func (r *Runtime) publicationJournal() (publication.Journal, error) {
	j, err := publication.New(r.Locations, r.Directory)
	j.ReviewAPI = r.API
	return j, err
}
