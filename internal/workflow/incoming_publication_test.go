package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func publicDisposition() value.Map {
	return value.Map{"id": "bounds", "status": "confirmed", "reason": "private notes", "references": []any{"parser.go:1"}, "severity": "high", "blocking": true, "publicComment": "Check bounds before indexing.", "discussionEvidence": "private search", "previouslyReported": false, "path": "parser.go", "line": 1}
}

func TestIncomingReviewActions(t *testing.T) {
	t.Parallel()
	row := publicDisposition()
	report := value.Map{"confirmed": []any{row}, "uncertain": []any{}}
	options := value.Map{"blocking_event": "REQUEST_CHANGES", "nonblocking_event": "COMMENT"}
	actions, err := reviewActions(report, nil, options, "private summary")
	if err != nil || len(actions) != 1 || actions[0]["event"] != "REQUEST_CHANGES" || actions[0]["body"] != "" {
		t.Fatal(actions, err)
	}
	data, _ := value.Canonical(actions)
	if strings.Contains(string(data), "private") {
		t.Fatal("private evidence leaked")
	}
	report["uncertain"] = []any{"unverified"}
	options["include_summary"] = true
	actions, err = reviewActions(report, nil, options, "Guard the boundary")
	if err != nil || actions[0]["event"] != "COMMENT" || actions[0]["body"] != "" {
		t.Fatal(actions, err)
	}
	report["uncertain"] = []any{}
	actions, err = reviewActions(report, nil, options, "Guard the boundary")
	if err != nil || actions[0]["body"] != "Guard the boundary" {
		t.Fatal(actions, err)
	}
	report["partial"] = true
	actions, err = reviewActions(report, nil, options, "Guard the boundary")
	if err != nil || len(actions) != 1 || actions[0]["event"] != "COMMENT" || actions[0]["body"] != "" {
		t.Fatal(actions, err)
	}
	delete(report, "partial")
	row["previouslyReported"] = true
	if _, err := reviewActions(report, nil, options, ""); err == nil {
		t.Fatal("missing historical route")
	}
	route := value.Map{"key": "bounds", "status": "eligible", "request": value.Map{"kind": "reply-inline", "parent": 2, "body": "Earlier issue"}}
	plan := value.Map{"findings": []any{route}}
	actions, err = reviewActions(report, plan, options, "")
	if err != nil || len(actions) != 1 || actions[0]["kind"] != "reply-inline" {
		t.Fatal(actions, err)
	}
	route["status"] = "recent_request"
	if a, err := reviewActions(report, plan, options, ""); err != nil || len(a) != 0 {
		t.Fatal(a, err)
	}
	route["status"] = "recover_required"
	if _, err := reviewActions(report, plan, options, ""); err == nil {
		t.Fatal("uncertain duplicate")
	}
}

func TestIncomingReviewLostResponse(t *testing.T) {
	t.Parallel()
	fixture := newFinalizerProofFixture(t)
	r := fixture.runtime
	r.PR = "https://github.com/o/r/pull/9"
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	finding := value.Map{"title": "Invalid access"}
	review := Outcome{ID: "discovery", Complete: true, configuredReview: true, currentReview: true, Report: value.Map{"complete": true, "findings": []any{finding}}, NativeEvidence: value.Map{"id": "independent"}}
	row := publicDisposition()
	row["id"] = fixFindingID(review, finding)
	fixture.inspect = func(request Request, report value.Map) { report["dispositions"] = []any{row} }
	actor := value.Map{"id": 2, "login": "alice"}
	var sends atomic.Int32
	r.API = decisionAPI(func(_ context.Context, m, path string, body value.Map) (any, error) {
		if m == "POST" && path == "graphql" {
			threads := value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}
			return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": r.PR, "headRefOid": head, "reviewThreads": threads}}}}, nil
		}
		if m == "POST" && path == "repos/o/r/pulls/9/reviews" {
			sends.Add(1)
			if body["event"] != "REQUEST_CHANGES" || body["body"] != "" || body["commit_id"] != head || !value.Equal(body["comments"], []any{value.Map{"body": row["publicComment"], "path": "parser.go", "line": 1, "side": "RIGHT"}}) {
				return nil, fmt.Errorf("unexpected review %v", body)
			}
			return nil, errors.New("lost review response")
		}
		if m != "GET" {
			return nil, errors.New("unexpected write")
		}
		switch path {
		case "repos/o/r":
			return value.Map{"permissions": value.Map{"pull": true}}, nil
		case "user":
			return actor, nil
		case "repos/o/r/pulls/9":
			return value.Merge(handlerPull(head), value.Map{"draft": false, "html_url": r.PR, "number": 9}), nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": base}}, nil
		case "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case "repos/o/r/pulls/9/files?per_page=100&page=1":
			return []any{value.Map{"filename": "parser.go", "patch": "@@ -1 +1 @@\n-old\n+new"}}, nil
		case "repos/o/r/pulls/9/reviews?per_page=100&page=1":
			if sends.Load() == 0 {
				return []any{}, nil
			}
			return []any{value.Map{"id": 42, "commit_id": head, "body": "", "state": "CHANGES_REQUESTED", "user": actor, "html_url": r.PR + "#review"}}, nil
		case "repos/o/r/pulls/9/reviews/42/comments?per_page=100&page=1":
			return []any{value.Map{"id": 77}}, nil
		case "repos/o/r/pulls/comments/77":
			return value.Map{"id": 77, "pull_request_review_id": 42, "user": actor, "original_commit_id": head, "original_line": 1, "body": row["publicComment"], "path": "parser.go", "side": "RIGHT", "pull_request_url": "https://api.github.com/repos/o/r/pulls/9"}, nil
		case "repos/o/r/issues/9/comments?per_page=100&page=1", "repos/o/r/pulls/9/comments?per_page=100&page=1":
			return []any{}, nil
		}
		return nil, fmt.Errorf("unexpected API route %s", path)
	})
	runner := func(ctx context.Context, id string, input plugin.Input) (value.Map, error) {
		control, err := tasks.OpenWorkflow(r.Locations, id, r.Directory)
		if err != nil {
			return nil, err
		}
		r.Engine.Lifecycle = control
		parent := config.Invocation{Skill: incomingOwner, Options: input.Options}
		child := Request{ID: id + "/post", policyRoot: id, incomingParent: &parent, Invocation: config.Invocation{Skill: postReviewSkill}}
		if sends.Load() > 0 {
			recovered, e := r.recoverIncoming(ctx, child)
			return value.Merge(recovered, value.Map{"complete": e == nil}), e
		}
		live, err := r.feedback(ctx, Request{})
		if err != nil {
			return nil, err
		}
		verify := Request{ID: id + "/verify", Role: "reviewer", Invocation: config.Invocation{Instructions: incomingVerification}, Inputs: value.Map{"head": head}, Checklist: tasks.CompletionChecklist()}
		verified, err := fixture.worker.Execute(ctx, verify)
		if err != nil {
			return nil, err
		}
		proof := &incomingProof{inspection: value.Map{"pr": r.PR, "head": head, "base": base, "target": base, "discussion": live.Report["fingerprint"]}, verifier: verify, dispositions: value.Map{value.String(row["id"]): row}, receipt: value.MustDigest(verified.NativeEvidence), followups: value.Map{"head": head, "findings": []any{}}}
		verified.incomingProof = proof
		child.incomingResults = []Outcome{review, verified}
		out, err := r.incomingPublication(ctx, child)
		return out.Report, err
	}
	ctx := t.Context()
	manager, err := plugin.New(ctx, r.Locations, runner)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background())
	accepted, err := manager.Start(ctx, plugin.Input{Directory: r.Directory, PR: r.PR, Skill: incomingOwner, Request: "Review and post verified findings"})
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	first, err := manager.Wait(ctx, id, 20*time.Second)
	if err != nil || first["state"] != "failed" || !strings.Contains(value.String(first["error"]), "publication_uncertain") || sends.Load() != 1 {
		t.Fatal(first["error"], err, sends.Load())
	}
	if _, err := manager.Resume(ctx, id, tasks.Continuation{Retry: true}); err != nil {
		t.Fatal(err)
	}
	final, err := manager.Wait(ctx, id, 20*time.Second)
	if err != nil || final["state"] != "succeeded" || value.Obj(final["result"])["status"] != "verified" || sends.Load() != 1 {
		t.Fatal(final, err, sends.Load())
	}
}
