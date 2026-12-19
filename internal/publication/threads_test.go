package publication

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestThreadResolutionRequiresVerifiedReplyAndSeparatePermission(t *testing.T) {
	t.Parallel()
	ctx, j := context.Background(), journal(t)
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	allowed, resolved, lost := false, false, true
	replies, resolutions := 0, 0
	comments := []any{}
	p := GitHubPublisher{ReplyJournal: &j, Authorize: func(_ context.Context, kind string, _ value.Map) error {
		if kind == "resolve-thread" && !allowed {
			return errors.New("resolution separately denied")
		}
		return nil
	}, API: gitHubAPI(func(_ context.Context, method, path string, body value.Map) (any, error) {
		if method == "GET" && path == "user" {
			return value.Map{"id": 7, "login": "owner"}, nil
		}
		if strings.Contains(path, "/git/ref/heads/") {
			tip := head
			if strings.HasSuffix(path, "/main") {
				tip = strings.Repeat("b", 40)
			}
			return value.Map{"object": value.Map{"sha": tip}}, nil
		}
		if method == "GET" && path == "repos/o/r/pulls/1" {
			return publicationPull(head, "Title", "Body"), nil
		}
		if method == "GET" && strings.HasPrefix(path, "repos/o/r/pulls/1/comments?") {
			return value.Clone(comments), nil
		}
		if method == "POST" && path == "repos/o/r/pulls/1/comments/301/replies" {
			replies++
			comments = append(comments, value.Map{"id": 401, "body": body["body"], "in_reply_to_id": 301, "html_url": pr + "#discussion_r401", "user": value.Map{"login": "owner"}})
			return comments[0], nil
		}
		if method == "POST" && path == "graphql" {
			if strings.Contains(value.String(body["query"]), "mutation(") {
				resolutions++
				resolved = true
				if lost {
					lost = false
					return nil, errors.New("resolution response lost")
				}
				return value.Map{}, nil
			}
			return value.Map{"data": value.Map{"node": value.Map{"id": "TH1", "isResolved": resolved, "pullRequest": value.Map{"url": pr, "headRefOid": head}, "comments": value.Map{"nodes": []any{value.Map{"databaseId": 301}}}}}}, nil
		}
		return nil, fmt.Errorf("unexpected offline thread call %s %s", method, path)
	})}
	answer := value.Map{"kind": "reply-inline", "pr": pr, "head": head, "parent": 301, "body": "Addressed", "feedback_identity": "thread:TH1", "feedback_proof": value.Map{"fixture": "verified native answer"}}
	expected, payload, err := p.Prepare(ctx, answer)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := j.Prepare(ctx, "reply-inline", pr, expected, payload)
	if err != nil {
		t.Fatal(err)
	}
	replyPath := value.String(reply["operation"])
	resolve := value.Merge(answer, value.Map{"kind": "resolve-thread", "thread": "TH1", "answer_operation": replyPath})
	allowed = true
	if _, _, err = p.Prepare(ctx, resolve); err == nil || resolved {
		t.Fatal("unpublished answer established resolution", err)
	}
	if _, err = j.Execute(ctx, replyPath, p, false); err != nil {
		t.Fatal(err)
	}
	allowed = false
	if _, _, err = p.Prepare(ctx, resolve); err == nil || resolved {
		t.Fatal("reply permission granted resolution", err)
	}
	allowed = true
	expected, payload, err = p.Prepare(ctx, resolve)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := j.Prepare(ctx, "resolve-thread", pr, expected, payload)
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(operation["operation"])
	if _, err = j.Execute(ctx, path, p, false); err == nil || !resolved || resolutions != 1 {
		t.Fatal("lost resolution not retained", err, resolutions)
	}
	if _, err = j.Execute(ctx, path, p, true); err != nil || resolutions != 1 || replies != 1 {
		t.Fatal("uncertain resolution/reply replayed", err, resolutions, replies)
	}
	allowed = false
	if _, err = j.Execute(ctx, path, p, true); err == nil {
		t.Fatal("verified receipt bypassed current permission")
	}
}
