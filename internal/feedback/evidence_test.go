package feedback

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type snapshotAPI func(string, string, value.Map) (any, error)

func (fn snapshotAPI) Call(_ context.Context, m, p string, v value.Map) (any, error) {
	return fn(m, p, v)
}

func TestPREvidenceHandoff(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"stable", "snapshot", "selection", "count", "metadata", "subject", "head", "handoff", "source", "copy", "reply", "title", "comment", "tamper", "role"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const pr = "https://github.com/o/r/pull/1"
			head := strings.Repeat("a", 40)
			title, reply, comment := "PR", "Resolved reply", "Comment"
			s := Snapshots{Directory: t.TempDir(), Locations: storage.Locations{Home: t.TempDir()}, Repository: "github.com/o/r", PR: pr}
			s.API = snapshotAPI(func(method, path string, body value.Map) (any, error) {
				if method == "GET" {
					switch path {
					case "repos/o/r/pulls/1/reviews?per_page=100&page=1":
						return []any{}, nil
					case "repos/o/r/issues/1/comments?per_page=100&page=1":
						return []any{value.Map{"id": 1, "body": comment}}, nil
					case "repos/o/r/pulls/1":
						return value.Map{"html_url": pr, "number": 1, "head": value.Map{"sha": head}}, nil
					}
				}
				if path != "graphql" || !strings.HasPrefix(value.String(body["query"]), "query") {
					return nil, fmt.Errorf("unexpected request")
				}
				page := func(nodes ...any) value.Map {
					return value.Map{"nodes": nodes, "pageInfo": value.Map{"hasNextPage": false}}
				}
				metadata := value.Map{"number": 1, "url": pr, "headRefOid": head, "title": title, "description": "Body", "headRefName": "branch", "headRepository": nil, "baseRefName": "main", "baseRefOid": head, "state": "OPEN", "isCrossRepository": false, "closingIssuesReferences": page([]any{}...)}
				if strings.Contains(value.String(body["query"]), "reviewThreads") {
					metadata["reviewThreads"] = page(value.Map{"id": "T1", "isResolved": true, "isOutdated": false, "comments": page(value.Map{"id": "C1", "databaseId": 1, "body": reply})}, value.Map{"id": "T2", "isResolved": false, "isOutdated": true, "comments": page(value.Map{"id": "C2", "databaseId": 2, "body": "Issue"})})
				}
				return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": metadata}}}, nil
			})
			file := filepath.Join(s.Directory, "rules")
			for _, name := range []string{"before", "after"} {
				if err := os.WriteFile(filepath.Join(s.Directory, name), []byte(name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink("before", file); err != nil {
				t.Fatal(err)
			}
			inline, err := s.Threads(ctx, value.Map{"anchor": "discussion_r2"})
			if err != nil {
				t.Fatal(err)
			}
			top, err := s.Conversation(ctx, value.Map{"snapshot": inline, "artifact": true})
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "snapshot":
				inline["items"] = []any{}
			case "selection":
				value.Obj(inline["selection"])["threadReferences"] = []any{"T1"}
			case "count":
				top["commentCount"] = 0
			case "metadata":
				delete(value.Obj(inline["pullRequest"]), "headRefName")
			case "subject":
				value.Obj(inline["pullRequest"])["url"] = pr + "2"
			}
			receipt, err := s.Collect(ctx, value.Map{"threads": inline, "conversation": top, "instructions": []any{"rules"}})
			switch mode {
			case "snapshot", "selection", "count", "metadata", "subject":
				if err == nil {
					t.Fatal("invalid evidence accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			input := value.Map{"handoff": receipt["path"], "sha256": receipt["sha256"], "head": head, "role": "feedback"}
			for _, role := range []string{"feedback", "decisions"} {
				input["role"] = role
				out, err := s.Evidence(ctx, input, false)
				if err != nil || len(value.List(out["threads"])) != 2 || len(value.List(out["conversation"])) != 1 || role == "feedback" && !value.Equal(out["unresolvedReferences"], []any{"T2"}) || role == "decisions" && out["unresolvedReferences"] != nil || !value.Equal(out["selection"], inline["selection"]) {
					t.Fatal(out, err)
				}
			}
			switch mode {
			case "head":
				input["head"] = "other"
			case "handoff":
				input["sha256"] = "wrong"
			case "role":
				input["role"] = "publish"
				if _, err := s.Evidence(ctx, input, false); err == nil {
					t.Fatal("unknown role")
				}
				return
			case "reply":
				reply = "Edited resolved reply"
			case "title":
				title = "Changed"
			case "comment":
				comment = "Edited"
			case "source":
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("after", file); err != nil {
					t.Fatal(err)
				}
			case "copy", "tamper":
				path := filepath.Join(filepath.Dir(value.String(receipt["path"])), "instructions-0.txt")
				if mode == "tamper" {
					path = value.String(value.Obj(value.Obj(receipt["snapshots"])["threads"])["path"])
				}
				if err := os.WriteFile(path, []byte("altered"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := s.Evidence(ctx, input, true)
			if mode == "stable" {
				if err != nil || result["unchanged"] != true || result["publicationAuthority"] != false {
					t.Fatal(result, err)
				}
			} else if err == nil {
				t.Fatal("stale evidence accepted", mode)
			}
		})
	}
}
