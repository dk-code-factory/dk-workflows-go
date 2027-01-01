package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Only public fields of independently verified dispositions may reach GitHub.
// A prior report has exactly one route from the Go follow-up planner.
func reviewActions(report, plan, options value.Map, summary string) ([]value.Map, error) {
	byID := value.Map{}
	for _, raw := range value.List(plan["findings"]) {
		item := value.Obj(raw)
		id := value.String(item["key"])
		if id == "" || byID[id] != nil {
			return nil, errors.New("ambiguous follow-up route")
		}
		byID[id] = item
	}
	actions := []value.Map{}
	comments := []any{}
	seen := map[string]bool{}
	blocking := false
	for _, raw := range value.List(report["confirmed"]) {
		row := value.Obj(raw)
		id := value.String(row["id"])
		if id == "" || seen[id] || row["status"] != "confirmed" || !value.Text(row["discussionEvidence"]) {
			return nil, errors.New("independent finding or discussion evidence missing")
		}
		seen[id] = true
		previous, ok := row["previouslyReported"].(bool)
		route := value.Obj(byID[id])
		if !ok || previous != (route != nil) {
			return nil, errors.New("finding route mismatch")
		}
		var comment value.Map
		if previous {
			delete(byID, id)
			switch route["status"] {
			case "eligible":
				reply := value.Obj(route["request"])
				if reply["kind"] != "reply-inline" || !value.Text(reply["body"]) || value.Int(reply["parent"]) <= 0 {
					return nil, errors.New("missing inline follow-up destination")
				}
				actions = append(actions, reply)
				continue
			case "review_candidate":
				comment = value.Obj(route["comment"])
			case "excluded", "covered_request", "recent_request":
				continue
			default:
				return nil, errors.New("prior finding needs recovery or renewed evidence")
			}
		} else {
			comment = value.Map{"path": row["path"], "line": row["line"], "side": "RIGHT", "body": row["publicComment"]}
		}
		if !value.Text(comment["body"]) || !value.Equal(comment["line"], row["line"]) || comment["path"] != row["path"] || comment["side"] != "RIGHT" {
			return nil, errors.New("public finding lacks verified changed-line evidence")
		}
		isBlocking, ok := row["blocking"].(bool)
		if !ok {
			return nil, errors.New("finding blocking classification required")
		}
		blocking = blocking || isBlocking
		comments = append(comments, comment)
	}
	if len(byID) != 0 {
		return nil, errors.New("unmatched follow-up route")
	}
	if len(comments) > 0 {
		event := options["nonblocking_event"]
		if blocking {
			event = options["blocking_event"]
		}
		if report["partial"] == true || len(value.List(report["uncertain"])) != 0 {
			event = "COMMENT"
		}
		if event != "COMMENT" && event != "REQUEST_CHANGES" {
			return nil, errors.New("finding delivery cannot approve")
		}
		if options["include_summary"] != true || report["partial"] == true || len(value.List(report["uncertain"])) > 0 {
			summary = ""
		} else if !value.Text(summary) {
			return nil, errors.New("configured repository summary missing")
		}
		actions = append(actions, value.Map{"kind": "post-review", "comments": comments, "event": event, "body": summary})
	}
	return actions, nil
}

func (r *Runtime) incomingAuthority(ctx context.Context, request Request) error {
	if r.Engine.Lifecycle == nil || request.policyRoot == "" || request.incomingParent == nil || request.incomingParent.Skill != incomingOwner || request.Inputs["analysis_only"] == true {
		return errors.New("incoming publication requires original workflow authority")
	}
	original, err := plugin.RetainedIncomingAdmission(ctx, r.Locations, request.policyRoot, r.Directory)
	if err != nil {
		return err
	}
	if original.PR != r.PR || !value.Text(original.Request) {
		return errors.New("incoming PR admission changed")
	}
	options := original.Options
	if original.Skill != incomingOwner {
		settings, err := r.Engine.Config.Effective(original.Skill, r.Repository, r.Engine.Upstream, options)
		if err != nil {
			return err
		}
		route, err := config.ParseInvocation(value.Obj(settings.Options["routes"])["other_pr"])
		if err != nil || route.Skill != incomingOwner {
			return errors.New("incoming review route changed")
		}
		options = route.Options
	}
	if !value.Equal(value.Merge(options, value.Map{}), value.Merge(request.incomingParent.Options, value.Map{})) {
		return errors.New("incoming permission options differ from admission")
	}
	groups, _, err := r.Engine.Config.Plan(incomingOwner, "tasks", r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return err
	}
	for _, group := range groups {
		for _, call := range group {
			if call.Skill == postReviewSkill && value.Equal(value.Merge(call.Options, value.Map{}), value.Merge(request.Invocation.Options, value.Map{})) {
				return nil
			}
		}
	}
	return errors.New("incoming publication stage no longer selected")
}

func (r *Runtime) postIncoming(ctx context.Context, request Request, proof *incomingProof, report value.Map) (Outcome, error) {
	out := Outcome{ID: request.ID, Report: report}
	if proof.inspection == nil || proof.inspection["pr"] != r.PR || proof.followups["head"] != proof.inspection["head"] {
		return out, errors.New("confirmed findings require current discussion and changed-line publication evidence")
	}
	if err := r.incomingAuthority(ctx, request); err != nil {
		return out, err
	}
	var verified Outcome
	for _, o := range request.incomingResults {
		if o.incomingProof == proof {
			verified = o
		}
	}
	native, err := r.semanticProof(ctx, proof.verifier, verified)
	if err != nil || value.MustDigest(native["native"]) != proof.receipt {
		return out, errors.Join(err, errors.New("original verification receipt required"))
	}
	if err := r.checkIncomingOriginal(ctx, native, proof, verified.Report); err != nil {
		return out, err
	}
	settings, err := r.Engine.Config.Effective(postReviewSkill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if err != nil {
		return out, err
	}
	actions, err := reviewActions(report, proof.followups, settings.Options, value.String(verified.Report["publicSummary"]))
	if err != nil {
		return out, err
	}
	if len(actions) == 0 {
		return complete(request, report), nil
	}
	j, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return out, err
	}
	adapter := publication.GitHubPublisher{API: r.API, Authorize: publication.ConfigAuthorization(r.Engine.Config, incomingOwner, r.Repository, r.Engine.Upstream, request.incomingParent.Options)}
	// A successful write changes the discussion. Reassess before selecting
	// another route, even if both findings came from one verifier.
	payload := value.Merge(actions[0], value.Map{"pr": r.PR, "head": proof.inspection["head"], "base": proof.inspection["base"], "target": proof.inspection["target"]})
	access, err := adapter.ExplicitAccess(ctx, payload, false)
	if err != nil {
		return out, err
	}
	owner, err := r.publicationOwner(access)
	if err != nil {
		return out, err
	}
	if owner != incomingOwner || value.Equal(access["actor"], access["author"]) {
		return out, errors.New("incoming publication cannot review the actor's own PR")
	}
	payload["actor_id"] = access["actor"]
	payload["publication_authority"] = value.Map{"run": request.policyRoot, "stage": request.ID, "verification": proof.receipt, "payload": value.MustDigest(payload)}
	payload["incoming_proof"] = native
	adapter.Guard = func(call context.Context, op value.Map, after bool) error {
		if err := r.incomingAuthority(call, request); err != nil {
			return err
		}
		a := value.Obj(value.Obj(op["request"])["approved"])
		if !publicationPayloadMatches(payload, a) {
			return errors.New("verified incoming payload changed")
		}
		fresh, err := adapter.ExplicitAccess(call, a, false)
		if err != nil || !value.Equal(access, fresh) {
			return errors.Join(err, errors.New("incoming access changed"))
		}
		if !after {
			currentOwner, err := r.publicationOwner(fresh)
			if err != nil || currentOwner != incomingOwner {
				return errors.Join(err, errors.New("incoming route changed"))
			}
			live, err := r.feedback(call, Request{})
			if err != nil || live.Report["fingerprint"] != proof.inspection["discussion"] {
				return errors.Join(err, errors.New("discussion changed before posting"))
			}
			current, err := r.semanticProof(call, proof.verifier, verified)
			if err != nil || !value.Equal(current, native) {
				return errors.Join(err, errors.New("verification receipt changed"))
			}
			if err := r.checkIncomingOriginal(call, native, proof, verified.Report); err != nil {
				return err
			}
			choices, err := r.Engine.Config.Effective(postReviewSkill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
			if err != nil || !value.Equal(choices.Options, settings.Options) {
				return errors.Join(err, errors.New("review delivery settings changed"))
			}
		}
		return r.checkPublicationAction(call, request, a, fresh)
	}
	expected, approved, err := adapter.Prepare(ctx, payload)
	if err != nil {
		return out, err
	}
	op, err := j.Prepare(ctx, value.String(payload["kind"]), r.PR, expected, approved)
	if err != nil {
		return out, err
	}
	path := value.String(op["operation"])
	report["publication_operation"] = path
	receipt, err := j.Execute(ctx, path, adapter, op["status"] != "prepared")
	if err != nil || receipt["status"] != "verified" {
		return out, errors.Join(err, errors.New("review delivery unverified"))
	}
	report["publication"] = receipt
	if len(actions) > 1 {
		out, err := needsRefresh(request.ID, errors.New("discussion updated, reassess remaining findings"))
		out.Report["publication"] = receipt
		return out, err
	}
	return complete(request, report), nil
}

func (r *Runtime) checkIncomingOriginal(ctx context.Context, ref value.Map, proof *incomingProof, report value.Map) error {
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok || worker.Store == nil {
		return errors.New("managed verifier required")
	}
	_, original, err := worker.Store.HistoricalAssignment(value.String(ref["key"]), value.String(ref["fingerprint"]), value.Obj(ref["native"]))
	if err != nil || !value.Equal(original["dispositions"], report["dispositions"]) || !value.Equal(original["publicSummary"], report["publicSummary"]) {
		return errors.Join(err, errors.New("original verification report changed"))
	}
	for _, raw := range value.List(original["dispositions"]) {
		row := value.Obj(raw)
		if !value.Equal(proof.dispositions[value.String(row["id"])], row) {
			return errors.New("disposition differs from original native verification")
		}
	}
	checks := value.Obj(value.Obj(proof.verifier.Inputs["review_context"])["independent_checks"])
	if err := r.Engine.confirmChecks(ctx, checks, original); err != nil {
		return err
	}
	return ctx.Err()
}

// Reconcile a prior uncertain effect before deciding whether a changed
// conversation needs further work. Never replay an old send on this path.
func (r *Runtime) recoverIncoming(ctx context.Context, request Request) (value.Map, error) {
	if request.policyRoot == "" || r.Engine.Lifecycle == nil || r.PR == "" || request.Inputs["analysis_only"] == true {
		return nil, nil
	}
	j, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return nil, err
	}
	ops, err := j.Operations(r.PR)
	if err != nil {
		return nil, err
	}
	for _, op := range ops {
		if op["status"] != "pending" {
			continue
		}
		a := value.Obj(value.Obj(op["request"])["approved"])
		auth := value.Obj(a["publication_authority"])
		if auth["run"] != request.policyRoot || auth["stage"] != request.ID || a["incoming_proof"] == nil {
			continue
		}
		if err := r.incomingAuthority(ctx, request); err != nil {
			return nil, err
		}
		proof := value.Obj(a["incoming_proof"])
		if _, err := tasks.ValidateNativeReceipt(ctx, r.Locations, value.String(proof["task"]), value.Obj(proof["native"])); err != nil || auth["verification"] != value.MustDigest(proof["native"]) {
			return nil, errors.Join(err, errors.New("original incoming receipt unavailable"))
		}
		adapter := publication.GitHubPublisher{API: r.API, Authorize: publication.ConfigAuthorization(r.Engine.Config, incomingOwner, r.Repository, r.Engine.Upstream, request.incomingParent.Options)}
		adapter.Guard = func(call context.Context, op value.Map, after bool) error {
			if !after {
				return errors.New("incoming recovery is read-only")
			}
			current, err := adapter.ExplicitAccess(call, a, false)
			if err != nil || !value.Equal(current["actor"], a["actor_id"]) {
				return errors.Join(err, errors.New("original review actor changed"))
			}
			return nil
		}
		return j.Execute(ctx, value.String(op["operation"]), adapter, true)
	}
	return nil, nil
}
