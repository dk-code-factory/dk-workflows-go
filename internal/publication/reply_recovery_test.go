package publication

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestReplyRecovery(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"reply-comment", "reply-inline", "review"} {
		t.Run(scenario, func(t *testing.T) {
			kind := scenario
			if scenario == "review" {
				kind = "reply-comment"
			}
			t.Parallel()
			ctx := context.Background()
			j := journal(t)
			const pr = "https://github.com/o/r/pull/1"
			head := strings.Repeat("a", 40)
			route, fragment, sourceKind := "issues", "issuecomment-", "issue_comment"
			if kind == "reply-inline" {
				route, fragment, sourceKind = "pulls", "discussion_r", "inline_comment"
			}
			comment := func(id int, body, login string) value.Map {
				m := value.Map{"id": id, "body": body, "user": value.Map{"login": login, "id": 7}, "html_url": pr + "#" + fragment + strconv.Itoa(id)}
				if id != 10 && kind == "reply-inline" {
					m["in_reply_to_id"] = 10
				}
				return m
			}
			source := comment(10, "Why?", "reader")
			rows := []any{source}
			if scenario == "review" {
				sourceKind = "review"
				source["html_url"] = pr + "#pullrequestreview-10"
				rows = []any{comment(5, "Other", "reader")}
			}
			sends := 0
			disagree := false
			list := "repos/o/r/" + route + "/1/comments"
			individual := "repos/o/r/" + route + "/comments/"
			api := gitHubAPI(func(_ context.Context, method, path string, body value.Map) (any, error) {
				switch path {
				case "repos/o/r/pulls/1":
					return publicationPull(head, "title", ""), nil
				case "repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
				case "repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": head}}, nil
				case "repos/o/r/pulls/1/reviews/10":
					if disagree {
						return nil, github.ErrNotFound
					}
					return source, nil
				case "user":
					return value.Map{"id": 7, "login": "writer"}, nil
				case list + "?per_page=100&page=1":
					return rows, nil
				case list, list + "/10/replies":
					if method != "POST" {
						t.Fatal(method)
					}
					sends++
					reply := comment(10+sends, value.String(body["body"]), "writer")
					rows = append(rows, reply)
					return reply, nil
				case "graphql":
					if !strings.Contains(value.String(body["query"]), "reviewThreads") {
						t.Fatal(body)
					}
					nodes := []any{}
					for _, raw := range rows {
						row := value.Obj(raw)
						c := value.Map{"id": strconv.Itoa(value.Int(row["id"])), "databaseId": row["id"], "body": row["body"], "author": row["user"], "url": row["html_url"]}
						if row["in_reply_to_id"] != nil {
							c["replyTo"] = value.Map{"id": "10"}
						}
						nodes = append(nodes, c)
					}
					page := value.Map{"hasNextPage": false}
					thread := value.Map{"id": "T", "isResolved": false, "isOutdated": false, "comments": value.Map{"nodes": nodes, "pageInfo": page}}
					pull := value.Map{"url": pr, "headRefOid": head, "reviewThreads": value.Map{"nodes": []any{thread}, "pageInfo": page}}
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": pull}}}, nil
				}
				if strings.HasPrefix(path, individual) {
					for _, raw := range rows {
						row := value.Obj(raw)
						if path == individual+strconv.Itoa(value.Int(row["id"])) {
							if disagree {
								return value.Merge(row, value.Map{"body": "different"}), nil
							}
							return row, nil
						}
					}
					return nil, github.ErrNotFound
				}
				t.Fatal(path)
				return nil, errors.New("unexpected")
			})
			j.ReviewAPI = api
			p := GitHubPublisher{API: api, ReplyJournal: &j, Authorize: func(context.Context, string, value.Map) error { return nil }}
			src := value.Map{"id": 10, "url": source["html_url"], "kind": sourceKind}
			a := value.Map{"pr": pr, "head": head, "kind": kind, "body": "original", "source": src, "feedback_proof": value.Map{"id": "proof"}}
			if kind == "reply-inline" {
				a["parent"] = 10
				src["thread_id"] = "T"
			}
			if kind == "reply-comment" {
				a["parent"] = 10
			}
			prepare := func(raw value.Map) (string, error) {
				expected, approved, err := p.Prepare(ctx, raw)
				if err != nil {
					return "", err
				}
				op, err := j.Prepare(ctx, kind, pr, expected, approved)
				return value.String(op["operation"]), err
			}
			path, err := prepare(a)
			if err != nil {
				t.Fatal(err)
			}
			recover := func(action string, d value.Map) (value.Map, error) {
				return j.ReviewRecovery(ctx, path, action+"-reply", d)
			}
			if _, err = recover("inspect", nil); err == nil {
				t.Fatal("unverified reply")
			}
			if _, err = j.Execute(ctx, path, p, false); err != nil {
				t.Fatal(err)
			}
			report, err := recover("inspect", nil)
			if err != nil {
				t.Fatal(err)
			}
			d := value.Map{"decision": "replacement_required", "reason": "original answer needed", "observation": report["fingerprint"]}
			if _, err = recover("dispose", d); err == nil {
				t.Fatal("replaced present answer")
			}
			if settled, err := j.ManagedReplyRecovery(ctx, a); err != nil || settled != nil {
				t.Fatal(settled, err)
			}
			value.Obj(rows[1])["body"] = "edited"
			if _, err := j.ManagedReplyRecovery(ctx, value.Merge(a, value.Map{"feedback_proof": value.Map{"id": "changed"}})); err == nil {
				t.Fatal("new proof bypassed edited reply")
			}
			if _, err = recover("dispose", d); err == nil {
				t.Fatal("accepted stale inspection")
			}
			disagree = true
			if _, err = recover("inspect", nil); err == nil {
				t.Fatal("ignored conflicting source")
			}
			disagree = false
			report, err = recover("inspect", nil)
			if err != nil || value.Obj(report["snapshot"])["reply_state"] != "edited" {
				t.Fatal(report, err)
			}
			d["decision"], d["observation"] = "no_replacement", report["fingerprint"]
			if _, err = recover("dispose", d); err != nil {
				t.Fatal(err)
			}
			if _, err = recover("reconcile", nil); err != nil {
				t.Fatal(err)
			}
			if settled, err := j.ManagedReplyRecovery(ctx, a); err != nil || settled["decision"] != "no_replacement" || settled["operation"] != path || settled["receipt"] != nil {
				t.Fatal(settled, err)
			}
			if _, err := j.ManagedReplyRecovery(ctx, value.Merge(a, value.Map{"body": "different"})); err == nil {
				t.Fatal("disposed another answer")
			}
			rows = rows[:1]
			if _, err = recover("reconcile", nil); err == nil {
				t.Fatal("stale decision")
			}
			report, err = recover("inspect", nil)
			if err != nil || value.Obj(report["snapshot"])["reply_state"] != "unavailable" {
				t.Fatal(report, err)
			}
			d["decision"], d["observation"] = "replacement_required", report["fingerprint"]
			decision, err := recover("dispose", d)
			if err != nil {
				t.Fatal(err)
			}
			if result, err := recover("dispose", d); err != nil || result["reused"] != true {
				t.Fatal(result, err)
			}
			if _, err = recover("reconcile", nil); err == nil {
				t.Fatal("unfulfilled obligation")
			}
			replacement := value.Merge(a, value.Map{"body": "replacement", "replaces": path, "reply_disposition": value.Obj(decision["disposition"])["disposition_id"], "publication_authority": value.Map{"run": "new"}})
			if _, err = prepare(replacement); err == nil {
				t.Fatal("missing separate authorization")
			}
			replacement["authorization"] = "publish a fresh answer"
			if kind == "reply-comment" {
				delete(replacement, "parent")
			}
			if _, err := j.ManagedReplyRecovery(ctx, a); err == nil {
				t.Fatal("accepted absent linked operation")
			}
			next, err := prepare(replacement)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = prepare(value.Merge(replacement, value.Map{"publication_authority": value.Map{"run": "duplicate"}})); err == nil {
				t.Fatal("duplicate replacement")
			}
			if _, err = j.Execute(ctx, next, p, false); err != nil {
				t.Fatal(err)
			}
			result, err := recover("reconcile", nil)
			if err != nil || value.Int(value.Obj(result["historical_receipt"])["id"]) != 11 || sends != 2 {
				t.Fatal(result, err, sends)
			}
			if kind == "reply-inline" {
				if err = p.checkAnsweredThread(ctx, value.Merge(a, value.Map{"answer_operation": path})); err == nil {
					t.Fatal("historical answer resolved thread")
				}
			}
			if settled, err := j.ManagedReplyRecovery(ctx, a); err != nil || settled["replacement_operation"] != next || settled["decision"] != "replacement_required" {
				t.Fatal(settled, err)
			}
			value.Obj(rows[1])["body"] = "changed again"
			if _, err := j.ManagedReplyRecovery(ctx, a); err == nil {
				t.Fatal("stale linked replacement")
			}
			if _, err = recover("reconcile", nil); err == nil {
				t.Fatal("replacement no longer present")
			}
		})
	}
}
