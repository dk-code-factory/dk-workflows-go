package github

import (
	"context"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"strings"
	"testing"
)

func connection(nodes []any, more bool, cursor string) value.Map {
	return value.Map{"nodes": nodes, "pageInfo": value.Map{"hasNextPage": more, "endCursor": cursor}}
}
func TestThreadsReadEveryCommentPageAndRejectChangedHead(t *testing.T) {
	t.Parallel()
	p := Pull{Repository: "o/r", URL: "https://github.com/o/r/pull/1", Head: strings.Repeat("a", 40), Number: 1}
	for _, changed := range []bool{false, true} {
		calls := 0
		api := apiFunc(func(_ context.Context, method, path string, body value.Map) (any, error) {
			calls++
			data := value.Map{}
			if calls == 1 {
				data["repository"] = value.Map{"pullRequest": value.Map{"url": "https://github.com/O/R/pull/1", "headRefOid": p.Head, "reviewThreads": connection([]any{value.Map{"id": "thread", "isResolved": false, "isOutdated": false, "comments": connection([]any{value.Map{"id": "comment-1"}}, true, "first")}}, false, "")}}
			} else {
				head := p.Head
				if changed {
					head = strings.Repeat("b", 40)
				}
				data["node"] = value.Map{"id": "thread", "pullRequest": value.Map{"url": "https://github.com/O/R/pull/1", "headRefOid": head}, "comments": connection([]any{value.Map{"id": "comment-2"}}, false, "")}
			}
			return value.Map{"data": data}, nil
		})
		threads, err := Threads(context.Background(), api, p)
		if changed {
			if err == nil {
				t.Fatal("accepted changed head during inner pagination")
			}
		} else if err != nil || calls != 2 || len(value.List(value.Obj(threads[0])["comments"])) != 2 {
			t.Fatal(threads, err, calls)
		}
	}
}
func TestChecksPendingPrecedesFailureAndUnknownConclusionsFail(t *testing.T) {
	t.Parallel()
	p := Pull{Repository: "o/r", URL: "https://github.com/o/r/pull/1", Head: strings.Repeat("a", 40)}
	runs := []any{value.Map{"id": 1, "head_sha": p.Head, "name": "failed", "status": "completed", "conclusion": "failure"}, value.Map{"id": 2, "head_sha": p.Head, "name": "pending", "status": "in_progress"}}
	api := apiFunc(func(_ context.Context, _, path string, _ value.Map) (any, error) {
		if strings.Contains(path, "check-runs") {
			return value.Map{"total_count": len(runs), "check_runs": runs}, nil
		}
		return value.Map{"total_count": 0, "statuses": []any{}}, nil
	})
	snapshot, err := CheckSnapshot(context.Background(), api, p)
	if err != nil || snapshot["result"] != "pending" {
		t.Fatal(snapshot, err)
	}
	value.Obj(runs[0])["conclusion"] = "new-unknown-state"
	if _, err = CheckSnapshot(context.Background(), api, p); err == nil {
		t.Fatal("unknown native conclusion treated as pending")
	}
}
