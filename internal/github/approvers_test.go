package github

import (
	"context"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRequestedReviewersPages(t *testing.T) {
	t.Parallel()
	second := value.Map{"users": []any{}, "teams": []any{value.Map{"slug": "last"}}}
	api := apiFunc(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			t.Fatal(method)
		}
		switch path {
		case "pull/requested_reviewers?per_page=100&page=1":
			return value.Map{"users": make([]any, 100), "teams": []any{}}, nil
		case "pull/requested_reviewers?per_page=100&page=2":
			return second, nil
		}
		t.Fatal(path)
		return nil, nil
	})
	got, err := RequestedReviewers(t.Context(), api, "pull")
	if err != nil || len(value.List(got["users"])) != 100 || !value.Equal(got["teams"], second["teams"]) {
		t.Fatal(got, err)
	}
	delete(second, "teams")
	if _, err := RequestedReviewers(t.Context(), api, "pull"); err == nil {
		t.Fatal("accepted truncated response")
	}
}
