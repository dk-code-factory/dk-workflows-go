package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFollowupRuntime(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	pr := "https://github.com/o/r/pull/2"
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	body := "missing bounds check"
	mutate := false
	api := decisionAPI(func(_ context.Context, m, path string, request value.Map) (any, error) {
		if path == "graphql" && m == "POST" && strings.Contains(value.String(request["query"]), "reviewThreads") {
			threads := value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}
			return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": pr, "headRefOid": head, "reviewThreads": threads}}}}, nil
		}
		if m != "GET" {
			return nil, fmt.Errorf("unexpected mutation %s", path)
		}
		switch path {
		case "repos/o/r/pulls/2":
			repo := value.Map{"full_name": "o/r"}
			return value.Map{"html_url": pr, "number": 2, "state": "open", "draft": false, "merged": false, "user": value.Map{"id": 1}, "commits": 1, "base": value.Map{"sha": base, "ref": "main", "repo": repo}, "head": value.Map{"sha": head, "ref": "feature", "repo": repo}}, nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": base}}, nil
		case "repos/o/r/pulls/2/commits?per_page=100&page=1":
			return []any{value.Map{"sha": head, "parents": []any{value.Map{"sha": base}}}}, nil
		case "repos/o/r/issues/2/comments?per_page=100&page=1":
			if mutate {
				body += "!"
			}
			return []any{value.Map{"id": 3, "body": body, "html_url": pr + "#issuecomment-3"}}, nil
		case "repos/o/r/pulls/2/comments?per_page=100&page=1", "repos/o/r/pulls/2/reviews?per_page=100&page=1":
			return []any{}, nil
		case "repos/o/r/pulls/2/files?per_page=100&page=1":
			return []any{value.Map{"filename": "a.go", "patch": "@@ -1 +1 @@\n-old\n+new"}}, nil
		}
		return nil, fmt.Errorf("unexpected endpoint %s", path)
	})
	r := Runtime{Locations: loc, Directory: t.TempDir(), Engine: &Engine{Config: config.Loader{Locations: loc}}, Repository: "github.com/o/r", PR: pr, API: api}
	journal, err := publication.New(loc, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	comments := []any{value.Map{"path": "a.go", "line": 1, "side": "RIGHT", "body": "prior correction"}}
	if _, err := journal.Prepare(t.Context(), "post-review", pr, value.Map{}, value.Map{"head": head, "comments": comments, "internal": "private"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Followups(t.Context(), "verify-discussion", nil); err == nil {
		t.Fatal("exposed internal verification inputs")
	}
	private, err := r.followups(t.Context(), "verify-discussion", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	op := value.Obj(value.List(private["operations"])[0])
	if !value.Equal(op["comments"], comments) || op["internal"] != nil {
		t.Fatal(op)
	}
	inspected, err := r.Followups(t.Context(), "inspect", nil)
	if err != nil {
		t.Fatal(err)
	}
	if inspected["context"] != private["context"] || value.Obj(value.List(inspected["operations"])[0])["comments"] != nil {
		t.Fatal(inspected)
	}
	locn := value.Map{"path": "a.go", "line": 1, "side": "RIGHT"}
	ref := "issuecomment-3"
	f := value.Map{"key": "bounds", "source": ref, "disposition": "confirmed", "evidence": "reproduced", "requests": []any{value.Map{"reference": ref}}, "latestRequest": ref, "coverage": value.Map{"evidence": "checked replies", "openThreads": []any{}, "currentRequests": []any{}}, "correction": "check bounds", "location": locn}
	input := value.Map{"context": inspected["context"], "head": head, "findings": []any{f}}
	report, err := r.Followups(t.Context(), "plan", input)
	if err != nil || report["publicationAuthority"] != false || value.Obj(value.List(report["findings"])[0])["status"] != "review_candidate" {
		t.Fatal(report, err)
	}
	locn["line"] = 2
	if _, err := r.Followups(t.Context(), "plan", input); err == nil || !strings.Contains(err.Error(), "changed line") {
		t.Fatal(err)
	}
	locn["line"] = 1
	body = "edited"
	if _, err := r.Followups(t.Context(), "plan", input); err == nil || !strings.Contains(err.Error(), "inspection context") {
		t.Fatal(err)
	}
	mutate = true
	if _, err := r.Followups(t.Context(), "inspect", nil); err == nil || !strings.Contains(err.Error(), "discussion changed") {
		t.Fatal(err)
	}
}
