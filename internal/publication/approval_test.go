package publication

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestApprovalLostResponse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	base := strings.Repeat("b", 40)
	actor, sends := 7, 0
	draft := false
	reviews := []any{}
	review := func(id, user int) value.Map {
		return value.Map{"id": id, "state": "APPROVED", "user": value.Map{"id": user, "login": "alice"}, "commit_id": head, "body": "", "html_url": pr + "#review"}
	}
	api := gitHubAPI(func(_ context.Context, m, path string, body value.Map) (any, error) {
		if m == "POST" && path == "repos/o/r/pulls/1/reviews" {
			if body["event"] != "APPROVE" || body["commit_id"] != head {
				t.Fatal(body)
			}
			sends++
			return nil, errors.New("response lost")
		}
		if m != "GET" {
			t.Fatal(m, path)
		}
		switch path {
		case "user":
			return value.Map{"login": "alice", "id": actor}, nil
		case "repos/o/r/pulls/1":
			return value.Merge(publicationPull(head, "Title", "Description"), value.Map{"draft": draft}), nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": base}}, nil
		case "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case "repos/o/r/pulls/1/reviews?per_page=100&page=1":
			return reviews, nil
		case "repos/o/r/pulls/1/reviews/42/comments?per_page=100&page=1":
			return []any{}, nil
		}
		t.Fatal(path)
		return nil, nil
	})
	p := GitHubPublisher{API: api, Authorize: func(context.Context, string, value.Map) error { return nil }, Guard: func(_ context.Context, op value.Map, _ bool) error {
		if value.Obj(value.Obj(op["request"])["expected"])["clean_review"] == nil {
			return errors.New("missing clean review")
		}
		return nil
	}}
	raw := value.Map{"pr": pr, "head": head, "base": base, "target": base, "kind": "post-review", "event": "APPROVE"}
	if _, _, err := p.Prepare(ctx, raw); err == nil {
		t.Fatal("self approval")
	}
	actor, draft = 8, true
	if _, _, err := p.Prepare(ctx, raw); err == nil {
		t.Fatal("draft approval")
	}
	draft = false
	expected, approved, err := p.Prepare(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	expected["clean_review"] = value.Map{"verification": "independent"}
	j := journal(t)
	op, err := j.Prepare(ctx, "post-review", pr, expected, approved)
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	if _, err := j.Execute(ctx, path, p, false); err == nil || sends != 1 {
		t.Fatal(err, sends)
	}
	for _, rows := range [][]any{{}, {review(42, 9)}, {review(42, 8), review(43, 8)}, {value.Merge(review(42, 8), value.Map{"commit_id": base})}} {
		reviews = rows
		if _, err := j.Execute(ctx, path, p, false); err == nil || sends != 1 {
			t.Fatal("ambiguous approval", rows, err, sends)
		}
	}
	reviews = []any{review(42, 8)}
	result, err := j.Execute(ctx, path, p, true)
	if err != nil || result["status"] != "verified" || sends != 1 {
		t.Fatal(result, err, sends)
	}
	reviews = []any{value.Merge(review(42, 8), value.Map{"state": "DISMISSED"}), review(43, 8)}
	if _, err := j.Execute(ctx, path, p, false); err == nil || sends != 1 {
		t.Fatal("replaced dismissed approval", err, sends)
	}
}
