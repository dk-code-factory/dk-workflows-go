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

type failedReviewSender struct{ publisher }

func (p *failedReviewSender) Send(context.Context, value.Map) (any, error) {
	p.sends++
	return value.Map{"body": "unrelated private content"}, p
}
func (*failedReviewSender) Error() string { return "HTTP 503: Authorization: secret diagnostic" }
func (*failedReviewSender) ExitCode() int { return 1 }

func TestReviewRequestProvenance(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := map[string]string{"CODEX_THREAD_ID": "thread-123", "CLAUDE_SESSION_ID": "private session payload", "DK_WORKFLOW_RUN_ID": "workflow:9"}
	j := journal(t)
	j.hostEnv = func(key string) string { return env[key] }
	const pr = "https://github.com/o/r/pull/1"
	op, err := j.Prepare(ctx, "request-review", pr, value.Map{}, value.Map{"reviewers": []any{"alice"}})
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	env["CODEX_THREAD_ID"] = "another-thread"
	env["DK_WORKFLOW_RUN_ID"] = "github_pat_ignored"
	p := &failedReviewSender{publisher: publisher{ready: true}}
	if _, err = j.Execute(ctx, path, p, false); err == nil {
		t.Fatal("missing send failure")
	}
	saved, err := j.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	failure := value.Obj(saved["failure"])
	if !value.Equal(saved["origin"], value.Map{"CODEX_THREAD_ID": "thread-123", "DK_WORKFLOW_RUN_ID": "workflow:9"}) || !value.Equal(failure["exit_status"], 1) || !value.Equal(failure["http_status"], 503) || failure["phase"] != "send" || !value.Text(value.Obj(saved["response"])["sha256"]) {
		t.Fatal(saved)
	}
	if _, err = j.Execute(ctx, path, p, true); err == nil {
		t.Fatal("unobserved delivery")
	}
	after, err := j.Load(path)
	if err != nil || p.sends != 1 || after["status"] != "pending" || !value.Equal(after["failure"], failure) || value.Obj(after["reconciliation_failure"])["phase"] != "reconcile" {
		t.Fatal(after, err)
	}
	data, err := value.Canonical(after)
	if err != nil || strings.Contains(string(data), "secret diagnostic") || strings.Contains(string(data), "unrelated private content") || reviewOrigin(j.hostEnv)["DK_WORKFLOW_RUN_ID"] != nil {
		t.Fatal("unsafe review request metadata")
	}
}
