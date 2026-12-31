package publication

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type gitHubAPI func(context.Context, string, string, value.Map) (any, error)

func (f gitHubAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	return f(ctx, method, path, body)
}
func publicationPull(head, title, body string) value.Map {
	return value.Map{"state": "open", "draft": true, "merged": false, "number": 1, "html_url": "https://github.com/o/r/pull/1", "user": value.Map{"id": 7}, "head": value.Map{"sha": head, "ref": "topic", "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": strings.Repeat("b", 40), "ref": "main", "repo": value.Map{"full_name": "o/r"}}, "title": title, "body": body}
}
func TestEditPublicationRechecksInputsAndNeverResends(t *testing.T) {
	t.Parallel()
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	title, body := "before", "body"
	sends := 0
	allowed := true
	p := GitHubPublisher{Authorize: func(context.Context, string, value.Map) error {
		if !allowed {
			return errors.New("permission withdrawn")
		}
		return nil
	}, API: gitHubAPI(func(_ context.Context, method, path string, fields value.Map) (any, error) {
		if strings.Contains(path, "/git/ref/heads/") {
			sha := head
			if strings.HasSuffix(path, "/main") {
				sha = strings.Repeat("b", 40)
			}
			return value.Map{"object": value.Map{"sha": sha}}, nil
		}
		if path != "repos/o/r/pulls/1" {
			t.Errorf("unexpected path %s", path)
		}
		if method == "PATCH" {
			sends++
			if v, ok := fields["title"]; ok {
				title = value.String(v)
			}
			if v, ok := fields["body"]; ok {
				body = value.String(v)
			}
		}
		return publicationPull(head, title, body), nil
	})}
	expected, request, e := p.Prepare(context.Background(), value.Map{"kind": "edit-pr", "pr": pr, "head": head, "fields": value.Map{"title": "after"}})
	if e != nil {
		t.Fatal(e)
	}
	j := journal(t)
	prepared, e := j.Prepare(context.Background(), "edit-pr", pr, expected, request)
	if e != nil {
		t.Fatal(e)
	}
	path := value.String(prepared["operation"])
	if _, e = j.Execute(context.Background(), path, p, false); e != nil {
		t.Fatal(e)
	}
	if sends != 1 || title != "after" {
		t.Fatal(sends, title)
	}
	if _, e = j.Execute(context.Background(), path, p, true); e != nil {
		t.Fatal(e)
	}
	if sends != 1 {
		t.Fatal("resent verified edit")
	}
	allowed = false
	if _, e = j.Execute(context.Background(), path, p, true); e == nil {
		t.Fatal("old receipt granted future authorization")
	}
	retained, e := j.Load(path)
	if e != nil || retained["status"] != "verified" || retained["receipt"] == nil {
		t.Fatal(retained, e)
	}
}
func TestPreparedSiblingBlockedByUncertainSend(t *testing.T) {
	t.Parallel()
	j := journal(t)
	ctx := context.Background()
	a, e := j.Prepare(ctx, "edit-pr", "target", value.Map{}, value.Map{"title": "first"})
	if e != nil {
		t.Fatal(e)
	}
	b, e := j.Prepare(ctx, "edit-pr", "target", value.Map{}, value.Map{"title": "second"})
	if e != nil {
		t.Fatal(e)
	}
	p := &publisher{ready: true, fail: true}
	if _, e = j.Execute(ctx, value.String(a["operation"]), p, false); e == nil {
		t.Fatal("lost uncertainty")
	}
	if _, e = j.Execute(ctx, value.String(b["operation"]), p, false); e == nil {
		t.Fatal("second mutation bypassed pending operation")
	}
	if p.sends != 1 {
		t.Fatal("dispatched sibling after uncertain send")
	}
}

func TestReviewRecipientsUseCaseInsensitiveIdentity(t *testing.T) {
	t.Parallel()
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	p := GitHubPublisher{Authorize: func(context.Context, string, value.Map) error { return nil }, API: gitHubAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			t.Errorf("reconciliation sent %s to %s", method, path)
			return nil, errors.New("reconciliation must not resend a review request")
		}
		if strings.HasSuffix(path, "/requested_reviewers?per_page=100&page=1") {
			return value.Map{"users": []any{value.Map{"login": "Alice"}}, "teams": []any{value.Map{"slug": "Core"}}}, nil
		}
		if strings.Contains(path, "/git/ref/heads/") {
			sha := head
			if strings.HasSuffix(path, "/main") {
				sha = strings.Repeat("b", 40)
			}
			return value.Map{"object": value.Map{"sha": sha}}, nil
		}
		return publicationPull(head, "title", ""), nil
	})}
	ctx := context.Background()
	for _, key := range []string{"reviewers", "team_reviewers"} {
		for _, recipients := range [][]any{{"Alice", "alice"}, {"K"}} {
			_, _, err := p.Prepare(ctx, value.Map{"kind": "request-review", "pr": pr, "head": head, key: recipients})
			if err == nil {
				t.Fatalf("accepted invalid %s: %v", key, recipients)
			}
		}
	}
	expected, request, err := p.Prepare(ctx, value.Map{"kind": "request-review", "pr": pr, "head": head, "reviewers": []any{"alice"}, "team_reviewers": []any{"core"}})
	if err != nil {
		t.Fatal(err)
	}
	j := journal(t)
	prepared, err := j.Prepare(ctx, "request-review", pr, expected, request)
	if err != nil {
		t.Fatal(err)
	}
	// A pending send must reconcile without resending, including after reopening.
	path := value.String(prepared["operation"])
	operation, err := j.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	operation["status"] = "pending"
	operation["intent"] = value.Map{"operation_id": operation["operation_id"], "request_hash": operation["request_hash"]}
	if err = storage.Write(path, operation); err != nil {
		t.Fatal(err)
	}
	if _, err = j.Execute(ctx, path, p, true); err != nil {
		t.Fatal(err)
	}
	if _, err = j.Execute(ctx, path, p, true); err != nil {
		t.Fatal(err)
	}
}

func TestReviewReconciliationKeepsVerifiedReceiptIdentity(t *testing.T) {
	t.Parallel()
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	review := func(id int, state string) value.Map {
		return value.Map{"id": id, "commit_id": head, "state": state, "body": "review", "user": value.Map{"login": "alice"}, "html_url": pr + "#review"}
	}
	reviews := []any{review(1, "COMMENTED")}
	p := GitHubPublisher{API: gitHubAPI(func(_ context.Context, _, path string, _ value.Map) (any, error) {
		if strings.Contains(path, "/comments?") {
			return []any{}, nil
		}
		if strings.Contains(path, "/reviews?") {
			return reviews, nil
		}
		t.Fatalf("unexpected API path %s", path)
		return nil, nil
	})}
	operation := value.Map{"status": "pending", "request": value.Map{"approved": value.Map{"kind": "post-review", "pr": pr, "head": head, "event": "COMMENT", "body": "review", "actor": "alice"}, "expected": value.Map{"review_ids": []any{}}}}
	first, err := p.Observe(context.Background(), operation)
	if err != nil {
		t.Fatal(err)
	}
	operation["status"], operation["receipt"] = "verified", first
	// A second matching review cannot make the original receipt ambiguous.
	reviews = append(reviews, review(2, "COMMENTED"))
	observed, err := p.Observe(context.Background(), operation)
	if err != nil || !value.Equal(value.Obj(observed)["id"], 1) {
		t.Fatal(observed, err)
	}
	// Removing or dismissing the original cannot substitute the later review.
	for _, replacement := range [][]any{{review(2, "COMMENTED")}, {review(1, "DISMISSED"), review(2, "COMMENTED")}} {
		reviews = replacement
		if _, err := p.Observe(context.Background(), operation); err == nil {
			t.Fatal("substituted a different review receipt")
		}
	}
}

func TestInlineReviewCommentRepositoryIdentityIgnoresDisplayCasing(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	for _, host := range []string{"github.com", "ghe.example.com"} {
		pr := "https://" + host + "/o/r/pull/1"
		apiURL := "https://" + host + "/api/v3/repos/o/r/pulls/1"
		if host == "github.com" {
			apiURL = "https://api.github.com/repos/o/r/pulls/1"
		}
		displayURL := strings.Replace(apiURL, "/o/r/", "/O/R/", 1)
		for _, test := range []struct {
			listed, observed string
			valid            bool
		}{
			{apiURL, displayURL, true},
			{displayURL, apiURL, true},
			{strings.Replace(apiURL, "/o/r/", "/other/repo/", 1), displayURL, false},
			{apiURL, strings.Replace(displayURL, "/pulls/1", "/pulls/2", 1), false},
		} {
			p := GitHubPublisher{API: gitHubAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" {
					t.Fatalf("unexpected write: %s %s", method, path)
				}
				switch path {
				case "repos/o/r/pulls/1/reviews/1/comments?per_page=100&page=1":
					return []any{value.Map{"id": 10, "pull_request_url": test.listed}}, nil
				case "repos/o/r/pulls/comments/10":
					return value.Map{"id": 10, "pull_request_review_id": 1, "pull_request_url": test.observed, "user": value.Map{"login": "alice"}, "original_commit_id": head, "commit_id": head, "path": "file.go", "line": 1, "original_line": 1, "side": "RIGHT", "body": "review"}, nil
				default:
					t.Fatalf("unexpected API route: %s", path)
					return nil, nil
				}
			})}
			request := value.Map{"pr": pr, "head": head, "actor": "alice", "comments": []any{value.Map{"path": "file.go", "line": 1, "side": "RIGHT", "body": "review"}}}
			comments, err := p.observeComments(context.Background(), request, value.Map{"id": 1})
			if test.valid {
				if err != nil || len(comments) != 1 {
					t.Fatalf("%s: %v %v", host, comments, err)
				}
			} else if err == nil {
				t.Fatalf("accepted conflicting PR identity for %s: %s / %s", host, test.listed, test.observed)
			}
		}
	}
}

func TestExplicitAccessChecksParentBeforeReadingInlineRoot(t *testing.T) {
	t.Parallel()
	const pr = "https://github.com/o/r/pull/1"
	reads := 0
	p := GitHubPublisher{API: gitHubAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		switch path {
		case "user":
			return value.Map{"login": "alice", "id": 12}, nil
		case "repos/o/r":
			return value.Map{"permissions": value.Map{"pull": true}}, nil
		case "repos/o/r/pulls/1":
			return value.Map{"html_url": pr, "state": "open", "user": value.Map{"id": 7}}, nil
		case "repos/o/r/pulls/comments/10":
			reads++
			return value.Map{"id": 10, "pull_request_url": "https://api.github.com/repos/O/R/pulls/1", "path": "file.go", "updated_at": "now"}, nil
		}
		t.Fatal("unexpected request", method, path)
		return nil, nil
	})}
	for _, kind := range []string{"reply-inline", "resolve-thread"} {
		for _, parent := range []any{nil, 0, -1, 10.5, "10", 10} {
			before := reads
			_, err := p.ExplicitAccess(context.Background(), value.Map{"pr": pr, "kind": kind, "parent": parent}, false)
			if (err == nil) != (parent == 10) || (reads != before) != (parent == 10) {
				t.Fatal(kind, parent, err, reads)
			}
		}
	}
}
