package publication

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Blocks evaluates a pending obligation for the proposed publication kind.
// A reply cannot notify reviewers through the review request endpoint.
func (j Journal) Blocks(ctx context.Context, op value.Map, kind string) bool {
	if op["status"] != "pending" {
		return false
	}
	if value.Obj(op["request"])["kind"] != "request-review" {
		return true
	}
	switch kind {
	case "reply-inline", "reply-comment":
		return false
	case "request-review":
		return true
	}
	_, err := j.currentReviewDecision(ctx, op)
	return err != nil
}

func (j Journal) reviewEvidence(ctx context.Context, op value.Map) (value.Map, error) {
	req := value.Obj(op["request"])
	a := value.Obj(req["approved"])
	pr := value.String(a["pr"])
	root, n, err := endpoint(pr)
	if err != nil || j.ReviewAPI == nil || req["kind"] != "request-review" || op["status"] != "pending" || normalizedTarget(pr) != req["target"] || !hasReviewRecipients(a) {
		return nil, errors.New("pending review request with matching PR and live reader required")
	}
	p := GitHubPublisher{API: j.ReviewAPI}
	live, err := p.metadata(ctx, pr)
	if err != nil {
		return nil, err
	}
	current, err := p.requested(ctx, a)
	if err != nil {
		return nil, err
	}
	timeline, err := github.Pages(ctx, p.API, root+"/issues/"+n+"/timeline", "")
	if err != nil {
		return nil, err
	}
	events := []any{}
	for _, raw := range timeline {
		row := value.Obj(raw)
		if row["event"] != "review_requested" && row["event"] != "review_request_removed" {
			continue
		}
		user, team := value.Obj(row["requested_reviewer"])["login"], value.Obj(row["requested_team"])["slug"]
		if containsIdentity(value.List(a["reviewers"]), user) || containsIdentity(value.List(a["team_reviewers"]), team) {
			event := projection(row, "id", "event", "created_at")
			event["reviewer"], event["team"] = user, team
			events = append(events, event)
		}
	}
	history, err := github.Pages(ctx, p.API, root+"/pulls/"+n+"/reviews", "")
	if err != nil {
		return nil, err
	}
	reviews := []any{}
	for _, raw := range history {
		row := value.Obj(raw)
		user := value.Obj(row["user"])["login"]
		if containsIdentity(value.List(a["reviewers"]), user) {
			review := projection(row, "id", "state", "submitted_at", "commit_id")
			review["reviewer"] = user
			reviews = append(reviews, review)
		}
	}
	after, err := p.metadata(ctx, pr)
	if err != nil || live["headRefOid"] != after["headRefOid"] {
		return nil, errors.Join(err, errors.New("PR changed during review request inspection"))
	}
	snapshot := value.Map{"pr": projection(live, "url", "headRefOid"), "requested": current.names, "identities": current.identities, "events": events, "reviews": reviews}
	return value.Map{"snapshot": snapshot, "fingerprint": value.MustDigest(value.Map{"intent": op["intent"], "snapshot": snapshot})}, nil
}

func validReviewDecision(d value.Map) bool {
	return len(d) == 3 && d["decision"] == "no_resend" && value.Text(d["reason"]) && value.Text(d["observation"])
}

func (j Journal) currentReviewDecision(ctx context.Context, op value.Map) (value.Map, error) {
	d := value.Obj(op["review_request_disposition"])
	if !validReviewDecision(d) {
		return nil, errors.New("explicit no_resend decision required")
	}
	evidence, err := j.reviewEvidence(ctx, op)
	if err != nil {
		return nil, err
	}
	if d["observation"] != evidence["fingerprint"] || !value.Equal(evidence, op["review_request_observation"]) {
		return nil, errors.New("review request evidence changed, inspect and reassess")
	}
	return d, nil
}

func disposedReview(path string, d value.Map) value.Map {
	return value.Map{"operation": path, "status": "disposed", "historical_status": "pending", "delivery": "unknown", "review_obligation": "no_resend", "disposition": d}
}

// ReviewRecovery never dispatches a request or creates a delivery receipt.
func (j Journal) ReviewRecovery(ctx context.Context, path, action string, d value.Map) (value.Map, error) {
	path, err := j.owned(path)
	if err != nil {
		return nil, err
	}
	dispatch, err := storage.Lock(ctx, filepath.Join(filepath.Dir(filepath.Dir(path)), ".dispatch.lock"))
	if err != nil {
		return nil, err
	}
	defer dispatch()
	unlock, err := storage.Lock(ctx, path+".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	op, err := j.Load(path)
	if err != nil {
		return nil, err
	}
	switch action {
	case "inspect-reply", "dispose-reply", "reconcile-reply":
		return j.recoverReply(ctx, path, op, action, d)
	}
	if action == "reconcile-review-request" {
		record, err := j.currentReviewDecision(ctx, op)
		if err != nil {
			return nil, err
		}
		return disposedReview(path, record), nil
	}
	if action != "inspect-review-request" && (action != "dispose-review-request" || !validReviewDecision(d)) {
		return nil, errors.New("use no_resend with a reason and inspected observation")
	}
	evidence, err := j.reviewEvidence(ctx, op)
	if err != nil {
		return nil, err
	}
	unchanged := value.Equal(evidence, op["review_request_observation"])
	if action == "dispose-review-request" {
		if !unchanged || d["observation"] != evidence["fingerprint"] {
			return nil, errors.New("inspect and reassess current review request evidence first")
		}
		if !value.Equal(d, op["review_request_disposition"]) {
			op["review_request_disposition"] = d
			if err := storage.Write(path, op); err != nil {
				return nil, err
			}
		}
		return disposedReview(path, d), nil
	}
	if !unchanged {
		op["review_request_observation"] = evidence
		if err := storage.Write(path, op); err != nil {
			return nil, err
		}
	}
	a := value.Obj(value.Obj(op["request"])["approved"])
	return value.Map{"operation": path, "historical_status": op["status"], "historical_failure": op["failure"], "historical_origin": op["origin"], "created_at": op["created_at"], "dispatch_started_at": op["dispatch_started_at"], "request_payload": projection(a, "reviewers", "team_reviewers"), "delivery": "unknown", "root_cause": "unknown", "fingerprint": evidence["fingerprint"], "current_observation": evidence["snapshot"]}, nil
}
