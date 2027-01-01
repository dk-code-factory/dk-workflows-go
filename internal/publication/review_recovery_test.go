package publication

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestReviewDisposition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	j := journal(t)
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	reviews := []any{value.Map{"id": 1, "user": value.Map{"login": "ALICE"}}, value.Map{"id": 2, "user": value.Map{"login": "bob"}}}
	api := gitHubAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			t.Fatal("recovery mutated GitHub", method)
		}
		switch path {
		case "repos/o/r/pulls/1":
			return publicationPull(head, "title", ""), nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case "repos/o/r/pulls/1/requested_reviewers?per_page=100&page=1":
			return value.Map{"users": []any{}, "teams": []any{}}, nil
		case "repos/o/r/issues/1/timeline?per_page=100&page=1":
			return []any{value.Map{"event": "review_request_removed", "id": 10, "requested_team": value.Map{"slug": "Core"}}, value.Map{"event": "commented"}}, nil
		case "repos/o/r/pulls/1/reviews?per_page=100&page=1":
			return reviews, nil
		}
		t.Fatal(path)
		return nil, nil
	})
	j.ReviewAPI = api
	a := value.Map{"pr": pr, "head": head, "reviewers": []any{"alice"}, "team_reviewers": []any{"core"}}
	m, err := j.Prepare(ctx, "request-review", pr, value.Map{}, a)
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(m["operation"])
	recoverRequest := func(action string, d value.Map) (value.Map, error) {
		return j.ReviewRecovery(ctx, path, action+"-review-request", d)
	}
	if _, err := recoverRequest("inspect", nil); err == nil {
		t.Fatal("inspected unsent operation")
	}
	p := &publisher{ready: true, fail: true}
	if _, err = j.Execute(ctx, path, p, false); err == nil {
		t.Fatal("expected lost response")
	}
	before, err := j.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = j.Prepare(ctx, "reply-inline", pr, value.Map{}, value.Map{}); err != nil {
		t.Fatal(err)
	}
	if _, err = j.Prepare(ctx, "edit-pr", pr, value.Map{}, value.Map{}); err == nil {
		t.Fatal("missing decision")
	}
	report, err := recoverRequest("inspect", nil)
	if err != nil {
		t.Fatal(err)
	}
	obs := value.Obj(report["current_observation"])
	if len(value.List(obs["reviews"])) != 1 || len(value.List(obs["events"])) != 1 || report["delivery"] != "unknown" {
		t.Fatal(report)
	}
	d := value.Map{"decision": "no_resend", "reason": " ", "observation": report["fingerprint"]}
	if _, err = recoverRequest("dispose", d); err == nil {
		t.Fatal("blank reason")
	}
	d["reason"] = "Reviewer already responded"
	reviews = reviews[:0]
	if _, err = recoverRequest("dispose", d); err == nil {
		t.Fatal("stale evidence")
	}
	report, err = recoverRequest("inspect", nil)
	if err != nil {
		t.Fatal(err)
	}
	d["observation"] = report["fingerprint"]
	if _, err = recoverRequest("dispose", d); err != nil {
		t.Fatal(err)
	}
	j = Journal{Root: j.Root, ReviewAPI: api}
	result, err := recoverRequest("reconcile", nil)
	if err != nil || result["status"] != "disposed" || result["delivery"] != "unknown" {
		t.Fatal(result, err)
	}
	if got, err := j.Execute(ctx, path, p, true); err != nil || !value.Equal(got, result) {
		t.Fatal(got, err)
	}
	after, err := j.Load(path)
	if err != nil || after["status"] != "pending" || after["receipt"] != nil || !value.Equal(after["failure"], before["failure"]) || !value.Equal(after["intent"], before["intent"]) {
		t.Fatal(after, err)
	}
	if _, err = j.Prepare(ctx, "request-review", pr, value.Map{}, a); err == nil {
		t.Fatal("permitted resend")
	}
	other, err := j.Prepare(ctx, "edit-pr", pr, value.Map{}, value.Map{})
	if err != nil {
		t.Fatal(err)
	}
	head = strings.Repeat("c", 40)
	if _, err := recoverRequest("reconcile", nil); err == nil {
		t.Fatal("changed head")
	}
	if _, err = j.Execute(ctx, value.String(other["operation"]), p, false); err == nil || p.sends != 1 {
		t.Fatal("sent with stale decision", err)
	}
}
