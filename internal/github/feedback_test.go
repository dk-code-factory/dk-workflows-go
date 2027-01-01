package github

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestStableFeedback(t *testing.T) {
	t.Parallel()
	p := Pull{URL: "https://github.com/o/r/pull/1", Repository: "o/r", Number: 1, Head: strings.Repeat("a", 40)}
	for _, mode := range []string{"stable", "edited", "resolved", "participant", "duplicate", "missing", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			reads := 0
			item := value.Map{"id": 2, "body": "Deferred until follow-up", "user": value.Map{"login": "peer"}}
			api := apiFunc(func(ctx context.Context, method, path string, body value.Map) (any, error) {
				switch {
				case strings.Contains(path, "/issues/1/comments?"):
					reads++
					if mode == "duplicate" {
						return []any{item, item}, nil
					}
					if mode == "missing" {
						return []any{value.Map{}}, nil
					}
					if mode == "edited" && reads == 2 {
						item["body"] = "Reconsider"
					}
					return []any{item}, nil
				case strings.Contains(path, "/reviews?"):
					return []any{value.Map{"id": 2, "body": "Settled decision"}}, nil
				case path == "graphql":
					author := "peer"
					if mode == "participant" && reads == 2 {
						author = "author"
					}
					comment := value.Map{"id": "discussion", "databaseId": 3, "body": "Should the author act?", "author": value.Map{"login": author}}
					thread := value.Map{"id": "thread", "isResolved": mode == "resolved" && reads == 2, "isOutdated": false, "comments": connection([]any{comment}, mode == "truncated", "")}
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": p.URL, "headRefOid": p.Head, "reviewThreads": connection([]any{thread}, false, "")}}}}, nil
				default:
					return []any{}, nil
				}
			})
			got, err := StableFeedback(t.Context(), api, p)
			if mode != "stable" {
				if err == nil {
					t.Fatal("accepted unstable or incomplete feedback", got)
				}
				return
			}
			if err != nil || reads != 2 || !value.Equal(got["comments"], []any{item}) || value.Obj(value.List(got["reviews"])[0])["body"] != "Settled decision" || len(value.List(got["threads"])) != 1 {
				t.Fatal(got, err, reads)
			}
		})
	}
}
