package ci

import (
	"net/url"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPRDiscoveryLimits(t *testing.T) {
	t.Parallel()
	reg := Registry{Repository: "github.com/o/r"}
	targets := []value.Map{{"test": "C"}, {"test": "B"}, {"test": "A"}, {"test": "A"}}
	queries := []string{}
	api := registryReader(func(path string) (any, error) {
		u, err := url.Parse(path)
		if err != nil || u.Path != "search/issues" {
			t.Fatal(path, err)
		}
		queries = append(queries, u.Query().Get("q"))
		return value.Map{"total_count": 0, "items": []any{}}, nil
	})
	found, err := reg.searchTests(t.Context(), api, targets, 2)
	if err != nil || len(found) != 0 || len(queries) != 2 || !strings.Contains(queries[0], "\"A\"") || !strings.Contains(queries[1], "\"B\"") {
		t.Fatal(queries, found, err)
	}
	calls := 0
	api = registryReader(func(path string) (any, error) {
		calls++
		return value.Map{"items": []any{value.Map{"number": 1, "html_url": "https://github.com/o/r/issues/1", "state": "open"}}, "total_count": 100}, nil
	})
	found, err = reg.searchTests(t.Context(), api, targets, 1)
	if err != nil || len(found) != 1 || calls != 1 {
		t.Fatal(found, calls, err)
	}
	entry := value.Map{"test": "A", "status": "active", "issue_url": "https://github.com/o/r/issues/1", "history": []any{"private"}}
	report := value.Map{"verification": value.Map{"entries": []any{entry}, "issue_errors": value.Map{"1": "a", "2": "b"}, "unavailable_issues": []any{1, 2}}, "missing": []any{1, 2}, "targets": []any{entry}, "unlinked_candidates": []any{targets[0], targets[0]}}
	page, err := CompactFlakes(report, 0, 1)
	if err != nil || page["total"] != 2 || page["next_offset"] != 1 || page["unlinked_candidates"] != 1 || page["missing_count"] != 2 || page["unavailable_issue_count"] != 2 || page["issue_error_count"] != 2 || len(value.Obj(page["issue_errors"])) != 1 || value.Obj(page["counts"])["active"] != 1 || value.Obj(value.List(page["entries"])[0])["history"] != nil {
		t.Fatal(page, err)
	}
}
