package workflow

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// This capability is constructed by the incoming-review controller, never by
// JSON input or model reports. It is rebuilt from original task evidence on
// continuation; only mutation intent/receipts are retained by the journal.
type forkReviewEvidence struct {
	pin      github.LifecyclePin
	check    func(context.Context) error
	snapshot string
	evidence string
}

func cleanIncomingReview(outcomes []Outcome) error {
	current := false
	var visit func([]Outcome) error
	visit = func(items []Outcome) error {
		for _, out := range items {
			if omittedConfiguredReview(out) {
				continue
			}
			if !out.Complete || out.Error != "" || out.Report["complete"] != true || len(value.List(out.Report["blockers"])) > 0 || len(value.List(out.Report["findings"])) > 0 {
				return errors.New("fork CI requires complete current review without findings or blockers")
			}
			if raw, exists := out.Report["blockers"]; exists {
				if _, ok := raw.([]any); !ok {
					return errors.New("review blockers must be an explicit list")
				}
			}
			current = current || out.currentReview
			if children, ok := out.Report["tasks"].([]Outcome); ok {
				if err := visit(children); err != nil {
					return err
				}
			} else {
				if _, ok := out.Report["findings"].([]any); !ok {
					return errors.New("review result lacks explicit finding coverage")
				}
			}
		}
		return nil
	}
	if err := visit(outcomes); err != nil {
		return err
	}
	if !current {
		return errors.New("fork CI requires a current configured reviewer stage")
	}
	return nil
}

func (r *Runtime) reviewConfiguration(call config.Invocation, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("recursive review configuration")
	}
	settings, err := r.Engine.Config.Effective(call.Skill, r.Repository, r.Engine.Upstream, call.Options)
	if err != nil {
		return nil, err
	}
	configured, err := r.Engine.Config.Configured(call, r.Repository, r.Engine.Upstream)
	if err != nil {
		return nil, err
	}
	result := value.Map{"invocation": configured, "settings": settings}
	for _, skill := range config.Catalog() {
		if call.Skill == skill {
			behavior, err := r.Engine.Config.Behavior(call.Skill, "", r.Repository, r.Engine.Upstream, call.Behavior, call.Options)
			if err != nil {
				return nil, err
			}
			result["behavior"] = behavior.Fingerprint
			break
		}
	}
	kinds := []string{}
	switch call.Skill {
	case "dk-workflows:dk-pr-review":
		kinds = []string{"tasks", "finalizers"}
	case "dk-workflows:dk-pr-reviewers-run":
		kinds = []string{"reviewers"}
	}
	for _, kind := range kinds {
		groups, _, err := r.Engine.Config.Plan(call.Skill, kind, r.Repository, r.Engine.Upstream, call.Options)
		if call.Skill == "dk-workflows:dk-pr-review" && kind == "tasks" && err == nil {
			var prefix [][]config.Invocation
			prefix, groups, err = r.Engine.planGroups(Request{Invocation: call})
			groups = append(prefix, groups...)
		}
		if err != nil {
			return nil, err
		}
		children := []any{}
		for _, group := range groups {
			for _, child := range group {
				// Instruction-only tasks have no separately owned settings.
				if verificationSlot(Request{Invocation: call}, child) {
					selected, err := r.Engine.Config.Behavior(call.Skill, "finding-verification", r.Repository, r.Engine.Upstream, call.Behavior, call.Options)
					if err != nil {
						return nil, err
					}
					result["finding-verification"] = selected.Fingerprint
				}
				if child.Skill == "" {
					children = append(children, child)
					continue
				}
				snapshot, err := r.reviewConfiguration(child, depth+1)
				if err != nil {
					return nil, err
				}
				children = append(children, snapshot)
			}
		}
		result[kind] = children
	}
	return result, nil
}

func (r *Runtime) beginIncomingReview(ctx context.Context, request Request) (*forkReviewEvidence, error) {
	if request.Inputs["analysis_only"] == true {
		return nil, errors.New("analysis-only review cannot approve fork CI")
	}
	pin, err := r.ObserveBoundary(ctx, "publication", request)
	if err != nil {
		return nil, err
	}
	p := pin.Pull
	actor, err := github.CurrentAccount(ctx, r.API)
	if err != nil {
		return nil, err
	}
	iteration, err := r.Engine.Config.Effective("dk-workflows:dk-pr-iter", r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return nil, err
	}
	route, err := Route(p.AuthorID, p.Host, actor, value.List(iteration.Options["personal_accounts"]))
	if err != nil {
		return nil, err
	}
	if p.Draft || route != "other_pr" {
		return nil, errors.New("fork approval requires another author's open non-draft PR")
	}
	// Incoming review cannot grant execution based on a different local source.
	read := func(ctx context.Context) (string, error) {
		current, err := r.ObserveBoundary(ctx, "publication", request)
		if err != nil {
			return "", err
		}
		if err := pin.Check(current, true, true, true); err != nil {
			return "", err
		}
		if err := r.checkMergeGate(request, current.Pull); err != nil {
			return "", err
		}
		if current.Pull.AuthorID != p.AuthorID {
			return "", errors.New("PR author changed since incoming review")
		}
		head, err := tasks.Git(ctx, r.Directory, "rev-parse", "HEAD")
		if err != nil || strings.TrimSpace(string(head)) != p.Head {
			return "", errors.New("incoming review checkout must match the reviewed PR head")
		}
		status, err := tasks.Git(ctx, r.Directory, "status", "--porcelain", "--untracked-files=all")
		if err != nil || len(status) != 0 {
			return "", errors.New("incoming review requires a clean pinned checkout")
		}
		source, err := tasks.ContinuationResourceContext(ctx, r.Directory)
		if err != nil {
			return "", err
		}
		feedback, err := r.feedback(ctx, request)
		if err != nil {
			return "", err
		}
		setup, err := r.RefreshSetupContext(ctx, request)
		if err != nil {
			return "", err
		}
		configuration, err := r.reviewConfiguration(request.Invocation, 0)
		if err != nil {
			return "", err
		}
		return value.MustDigest(value.Map{"source": source, "pull": current.Pull, "actor": actor, "feedback": feedback.Report, "setup": setup.Inputs["repository_setup"], "configuration": configuration}), nil
	}
	initial, err := read(ctx)
	if err != nil {
		return nil, err
	}
	return &forkReviewEvidence{pin: pin, snapshot: initial, check: func(ctx context.Context) error {
		// This live finalizer is a controller observation, never a managed
		// task claim. Every outstanding native claim belongs to other work.
		store, err := tasks.New(r.Locations, r.Repository, r.PR, r.Directory)
		if err != nil {
			return err
		}
		manifest, err := store.Read()
		if err != nil {
			return err
		}
		for _, raw := range value.Obj(manifest["entries"]) {
			if value.Obj(raw)["claim"] != nil {
				return errors.New("unfinished managed PR task blocks fork CI approval")
			}
		}
		currentActor, err := github.CurrentAccount(ctx, r.API)
		if err != nil {
			return err
		}
		if currentActor != actor {
			return errors.New("GitHub actor changed since incoming review")
		}
		iteration, err := r.Engine.Config.Effective("dk-workflows:dk-pr-iter", r.Repository, r.Engine.Upstream, nil)
		if err != nil {
			return err
		}
		route, err := Route(p.AuthorID, p.Host, currentActor, value.List(iteration.Options["personal_accounts"]))
		if err != nil {
			return err
		}
		if route != "other_pr" {
			return errors.New("fork CI approval requires another author's PR")
		}
		settings, err := r.Engine.Config.Effective("dk-workflows:dk-pr-review", r.Repository, r.Engine.Upstream, request.Invocation.Options)
		if err != nil {
			return err
		}
		if value.Obj(settings.Options["permissions"])["approve_fork_ci"] != true {
			return errors.New("current incoming-review policy denies approve_fork_ci")
		}
		if err := r.Engine.checkDecisionPolicies(ctx, request); err != nil {
			return err
		}
		current, err := read(ctx)
		if err != nil {
			return err
		}
		if current != initial {
			return errors.New("review source, discussion, setup or selected configuration changed; needs-refresh")
		}
		return nil
	}}, nil
}

func (r *Runtime) approveForkCI(ctx context.Context, request Request) (Outcome, error) {
	if request.incomingParent != nil && request.Inputs["analysis_only"] == true {
		return complete(request, value.Map{"fork_ci": "analysis_only"}), nil
	}
	e := request.forkReview
	if e == nil || e.check == nil || e.evidence == "" {
		return Outcome{}, errors.New("fork CI approval requires controller-owned complete incoming-review evidence")
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return Outcome{}, err
	}
	ready := func(ctx context.Context) error {
		if err := e.check(ctx); err != nil {
			return err
		}
		return r.CheckDecisionAction(ctx, request, policies.Action{Boundary: "publication", Changes: nil, Evidence: value.MustDigest(value.Map{"fork_review": e.evidence, "pin": e.pin})})
	}
	publisher := publication.ForkCI{API: r.API, Review: e.evidence, Ready: ready, Wait: 20 * time.Second}
	p := e.pin.Pull
	operations, err := journal.Operations(p.URL)
	if err != nil {
		return Outcome{}, err
	}
	completed := []any{}
	retain := func(result value.Map) {
		completed = append(completed, value.Map{"operation": result["operation"], "receipt": result["receipt"]})
	}
	blocked := func(operation string, err error) (Outcome, error) {
		report := value.Map{"complete": false, "status": "blocked", "pr": p.URL, "head": p.Head, "operations": completed, "ci_success": nil}
		if operation != "" {
			report["operation"] = operation
		}
		return Outcome{ID: request.ID, State: "blocked", Report: report}, err
	}
	// Reconcile original intents before preparing another run. No uncertain
	// response, delayed transition or advanced attempt can authorize a resend.
	for _, op := range operations {
		raw := value.Obj(op["request"])
		if raw["kind"] != "ci-approve" {
			if journal.Blocks(ctx, op, "ci-approve") {
				return blocked(value.String(op["operation"]), errors.New("pending publication requires reconciliation before fork CI approval"))
			}
			continue
		}
		result := op
		if op["status"] == "pending" {
			result, err = journal.Execute(ctx, value.String(op["operation"]), publication.ForkCI{API: r.API, ReconcileOnly: true}, true)
			if err != nil {
				return blocked(value.String(op["operation"]), err)
			}
		}
		pull := value.Obj(value.Obj(raw["approved"])["pull"])
		if result["status"] == "verified" && pull["Head"] == p.Head && pull["BaseTip"] == p.BaseTip {
			retain(result)
		}
	}
	if err := ready(ctx); err != nil {
		return blocked("", err)
	}
	gates, err := github.ForkGates(ctx, r.API, p)
	if err != nil {
		return blocked("", err)
	}
	for _, gate := range gates {
		identity := p
		identity.Title, identity.Body = "", ""
		approved := value.Map{"pull": value.Clone(identity), "run_id": gate["id"], "attempt": gate["attempt"], "repository_id": gate["repository_id"], "head_repository_id": gate["head_repository_id"]}
		op, err := journal.Prepare(ctx, "ci-approve", p.URL, value.Map{"review": e.evidence}, approved)
		if err != nil {
			return blocked("", err)
		}
		operation := value.String(op["operation"])
		result, err := journal.Execute(ctx, operation, publisher, false)
		if err != nil {
			return blocked(operation, err)
		}
		retain(result)
	}
	if err := ready(ctx); err != nil {
		return blocked("", err)
	}
	remaining, err := github.ForkGates(ctx, r.API, p)
	if err != nil || len(remaining) != 0 {
		return blocked("", errors.Join(err, errors.New("fork execution gates remain or cannot be observed")))
	}
	// Enumeration can span several pages. Recheck review inputs even
	// when no gate needed a dispatch.
	if err := ready(ctx); err != nil {
		return blocked("", err)
	}
	sort.Slice(completed, func(i, j int) bool {
		return value.String(value.Obj(completed[i])["operation"]) < value.String(value.Obj(completed[j])["operation"])
	})
	return complete(request, value.Map{
		"context_digest": e.snapshot, "review_digest": e.evidence, "upstream": r.Engine.Upstream,
		"pr": p.URL, "head": p.Head, "target": p.BaseTip, "base": p.Base,
		"status": "verified", "noop": len(completed) == 0, "eligible_runs_remaining": 0,
		"operations": completed, "approved_runs": len(completed), "ci_success": nil,
	}), nil
}
