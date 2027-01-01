package feedback

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type threadReader func(string, value.Map) (value.Map, error)

func (fn threadReader) Call(_ context.Context, method, path string, input value.Map) (any, error) {
	if method != "POST" || path != "graphql" || !strings.HasPrefix(value.String(input["query"]), "query") {
		return nil, fmt.Errorf("unexpected request")
	}
	data, err := fn(value.String(input["query"]), value.Obj(input["variables"]))
	return value.Map{"data": data}, err
}

func TestThreadSnapshot(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"review", "inline", "artifact", "missing", "wrong", "changing", "duplicate", "unstable", "empty", "retry", "malformed"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			const pr = "https://github.com/o/r/pull/1"
			const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			const review = "pullrequestreview-4294967300"
			ctx := t.Context()
			s := Snapshots{Directory: t.TempDir(), Locations: storage.Locations{Home: t.TempDir()}, Repository: "github.com/o/r", PR: pr}
			rounds := 0
			page := func(cursor string, items ...any) value.Map {
				return value.Map{"nodes": items, "pageInfo": value.Map{"hasNextPage": cursor != "", "endCursor": cursor}}
			}
			comment := func(id, text, date string) value.Map {
				return value.Map{"id": "N" + id, "databaseId": id, "body": text, "createdAt": date, "author": value.Map{"login": "reviewer"}, "pullRequestReview": value.Map{"id": "review", "databaseId": "4294967300"}}
			}
			s.API = threadReader(func(query string, vars value.Map) (value.Map, error) {
				pull := value.Map{"url": pr, "headRefOid": head}
				switch {
				case strings.Contains(query, "closingIssuesReferences"):
					if vars["cursor"] == nil {
						rounds++
						pull["closingIssuesReferences"] = page("more", value.Map{"id": "A"})
					} else {
						pull["closingIssuesReferences"] = page("", value.Map{"id": "B"})
					}
					pull["title"], pull["description"], pull["number"] = "Review", "Details", 1
					if mode == "unstable" || mode == "retry" && rounds == 1 {
						pull["title"] = fmt.Sprint(rounds)
					}
				case strings.Contains(query, "reviewThreads"):
					if !strings.Contains(query, "fullDatabaseId") {
						return nil, fmt.Errorf("truncated IDs")
					}
					thread := value.Map{"id": "T2", "path": "a", "originalLine": 20, "isResolved": false, "isOutdated": true, "viewerCanResolve": true, "comments": page("next", comment("4294967301", "Reply", "2"))}
					if mode == "empty" {
						thread["comments"] = page("", []any{}...)
					}
					if mode == "malformed" {
						delete(thread, "isResolved")
					}
					if vars["cursor"] == nil {
						pull["reviewThreads"] = page("next", thread)
					} else {
						other := value.Map{"id": "T1", "path": "a", "line": 2, "isResolved": false, "isOutdated": false, "comments": page("", comment("9", "First", "0"))}
						if mode == "duplicate" {
							other["id"] = "T2"
						}
						resolved := value.Map{"id": "T3", "isResolved": true, "isOutdated": false, "comments": page("", comment("8", "Resolved", "0"))}
						pull["reviewThreads"] = page("", resolved, other)
					}
				case strings.Contains(query, "PullRequestReviewThread"):
					repeated := comment("4294967301", "Reply", "2")
					if mode == "changing" {
						repeated["body"] = "Changed during pagination"
					}
					return value.Map{"node": value.Map{"id": "T2", "pullRequest": pull, "comments": page("", repeated, comment("4294967302", "Original", "1"))}}, nil
				default:
					return nil, fmt.Errorf("unknown query")
				}
				return value.Map{"repository": value.Map{"pullRequest": pull}}, nil
			})
			input := value.Map{"anchor": review}
			switch mode {
			case "inline":
				input["anchor"] = "discussion_r4294967301"
			case "missing":
				input["anchor"] = "discussion_r11"
			case "wrong":
				input["anchor"] = "issuecomment-1"
			case "artifact":
				input["artifact"] = true
			}
			got, err := s.Threads(ctx, input)
			switch mode {
			case "review", "inline", "artifact", "retry":
				if err != nil {
					t.Fatal(err)
				}
			default:
				if err == nil {
					t.Fatal("accepted", mode)
				}
				return
			}
			if mode == "artifact" {
				got, err = s.load("threads", got)
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "retry" && rounds != 3 || mode != "retry" && rounds != 2 {
				t.Fatal(rounds)
			}
			items := value.List(got["items"])
			if len(items) != 2 || len(value.List(got["threads"])) != 3 || len(value.List(value.Obj(got["pullRequest"])["closingIssuesReferences"])) != 2 || value.Obj(items[0])["reference"] != "T1" || value.Obj(items[1])["text"] != "Original" || len(value.List(value.Obj(items[1])["conversation"])) != 2 {
				t.Fatal(got)
			}
			want := []any{"T1", "T2", "T3"}
			if mode == "inline" {
				want = []any{"T2"}
			}
			if !value.Equal(value.Obj(got["selection"])["threadReferences"], want) {
				t.Fatal(got)
			}
			url, anchor, err := github.ResolveThreadURL(ctx, s.Directory, s.Repository, pr+"/?tab=files#"+review)
			if err != nil || url != pr || anchor != review {
				t.Fatal(url, anchor, err)
			}
			if url, _, err = github.ResolveThreadURL(ctx, s.Directory, s.Repository, "1"); err != nil || url != pr {
				t.Fatal(url, err)
			}
		})
	}
}
