package github

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSuggestionFences(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		body, replacement string
		native, automatic bool
	}{
		{"```suggestion``` is inline", "", false, false},
		{"```foo()``` should be:\n```suggestion\nbar()\n```", "bar()", true, true},
		{"~~~code `sample`\n```suggestion\nbar()\n```\n~~~", "", false, false},
		{"Use a consistent return tuple.", "", false, false},
		{"```suggestion\nreturn self.RETHROW, None, None\n```", "return self.RETHROW, None, None", true, true},
		{"```suggestion\n```", "", true, true},
		{"~~~suggestion\r\na\r\n~~~", "a", true, true},
		{"```suggestion\na\n````", "a", true, true},
		{"````markdown\n```suggestion\nx\n```\n````", "", false, false},
		{"```suggestion:-1+2\nx\n```", "", true, false},
		{"```suggestion\nx", "", true, false},
		{"```suggestion\nx\n```\n```suggestion\ny\n```", "", true, false},
	} {
		r, native := SuggestionReplacement(test.body)
		if native != test.native || (r != nil) != test.automatic || (r != nil && *r != test.replacement) {
			t.Fatalf("%q: %v %v", test.body, r, native)
		}
	}
}

func TestSuggestionSourceIdentity(t *testing.T) {
	t.Parallel()
	p := Pull{Host: "github.com", Repository: "scylladb/python-driver", URL: "https://github.com/scylladb/python-driver/pull/1355", Number: 1355}
	original := value.Map{"id": 4902140698, "html_url": p.URL + "#discussion_r4902140698", "pull_request_url": "https://api.github.com/repos/scylladb/python-driver/pulls/1355", "user": value.Map{"login": "github-code-quality[bot]"}, "body": "Use a consistent return tuple.", "updated_at": "2026-12-13T03:52:06Z", "path": "tests/integration/_schema.py", "commit_id": strings.Repeat("a", 40), "side": "RIGHT", "line": 35}
	api := suggestionFixtureAPI(func(_ context.Context, method, route string, _ value.Map) (any, error) {
		if method != "GET" || route != "repos/scylladb/python-driver/pulls/comments/4902140698" {
			t.Fatal(method, route)
		}
		return original, nil
	})
	s, err := FetchSuggestion(context.Background(), api, p, 4902140698)
	if err != nil || s.Replacement != nil || s.ID != 4902140698 || s.StartLine != 35 {
		t.Fatal(s, err)
	}
	for _, side := range []value.Map{{"side": "LEFT"}, {"side": ""}, {"side": "LEFT", "start_line": 32, "start_side": "RIGHT"}, {"start_side": "LEFT"}} {
		row := value.Merge(original, side)
		row["body"] = "```suggestion\nupdated\n```"
		got, err := Suggestions([]any{row}, p)
		if err != nil || len(got) != 1 || got[0].Replacement != nil {
			t.Fatal("invalid side exposed automatic edit", got, err)
		}
	}
	for key, bad := range map[string]any{"id": 5, "html_url": "https://github.com/other/repo/pull/1355#discussion_r4902140698", "pull_request_url": "https://api.github.com/repos/other/repo/pulls/1355", "path": "../escape", "in_reply_to_id": 1, "updated_at": ""} {
		changed := value.Clone(original).(value.Map)
		changed[key] = bad
		if _, err := suggestion(changed, p); err == nil {
			t.Fatal("accepted changed source", key)
		}
	}
	list, err := Suggestions([]any{original, value.Merge(original, value.Map{"id": 2, "user": value.Map{"login": "human"}})}, p)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
}

type suggestionFixtureAPI func(context.Context, string, string, value.Map) (any, error)

func (f suggestionFixtureAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	return f(ctx, method, path, body)
}

func TestSuggestionPathBoundaries(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"", ".", "..", "../escape", "/absolute", "a/../b", "a//b", "a\\b", ".git/config", "a/.GiT/config", "a\x00b"} {
		if SafeSuggestionPath(path) {
			t.Fatal(fmt.Sprintf("accepted %q", path))
		}
	}
	if !SafeSuggestionPath("tests/integration/_schema.py") {
		t.Fatal("valid path rejected")
	}
}
