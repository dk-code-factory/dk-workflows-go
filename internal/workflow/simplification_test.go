package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSimplificationFindings(t *testing.T) {
	t.Parallel()
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	ctx := t.Context()
	drift := false
	api := decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		switch method + " " + path {
		case "GET repos/o/r/pulls/1":
			return handlerPull(head), nil
		case "GET repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": base}}, nil
		case "GET repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case "GET repos/o/r/pulls/1/files?per_page=100&page=1":
			if drift {
				head = strings.Repeat("c", 40)
			}
			return []any{value.Map{"filename": "f.go", "patch": "@@ -1,2 +1,2 @@\n unchanged\n-old\n+new"}}, nil
		}
		t.Fatal(method, path)
		return nil, nil
	})
	r := Runtime{Engine: &Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}, PR: "https://github.com/o/r/pull/1", Repository: "github.com/o/r", API: api}
	pin, err := github.ObserveLifecycle(ctx, api, r.Repository, r.PR)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Role: "reviewer", Invocation: config.Invocation{Skill: config.Simplifier, Instructions: "Original assignment"}, lifecycle: &pin}
	bound, err := r.bindSimplification(req)
	if err != nil || !strings.Contains(bound.Invocation.Instructions, "Original assignment") {
		t.Fatal(err)
	}
	check := func(b Request, report value.Map, want bool) {
		t.Helper()
		if err := r.checkSimplification(ctx, b, report); (err == nil) != want {
			t.Fatal(report, err)
		}
	}
	check(bound, value.Map{"findings": []any{}, "deferred_observations": []any{"Broad cleanup"}}, true)
	check(bound, value.Map{"findings": []any{"unanchored"}}, false)
	finding := value.Map{"path": "f.go", "line": 2, "description": "Inline a wrapper", "complexity_reduced": "one indirection", "edit_scope": "new line", "priority_tradeoff": "single edit", "behavior_preservation": "same call and arguments", "verification": "run unit tests", "priority": "change-first", "touches_untouched_code": false}
	report := value.Map{"findings": []any{finding}}
	check(bound, report, true)
	for key := range finding {
		bad := value.Obj(value.Clone(finding))
		delete(bad, key)
		check(bound, value.Map{"findings": []any{bad}}, false)
	}
	finding["line"] = 1
	check(bound, report, false)
	finding["line"] = 2
	finding["touches_untouched_code"] = true
	check(bound, report, false)
	req.Invocation.Options = value.Map{"priority": "code-first", "allow_untouched_code": true}
	broad, err := r.bindSimplification(req)
	if err != nil {
		t.Fatal(err)
	}
	check(broad, report, false)
	finding["priority"] = "code-first"
	check(broad, report, false)
	finding["related_reason"] = "the single call site uses this wrapper"
	check(broad, report, true)
	req.Validate = func(value.Map) error { return errors.New("prior validator") }
	strict, err := r.bindSimplification(req)
	if err != nil {
		t.Fatal(err)
	}
	check(strict, report, false)
	req.Role = "implementation"
	if _, err := r.bindSimplification(req); err == nil {
		t.Fatal("writer role accepted")
	}
	drift = true
	check(broad, report, false)
}
