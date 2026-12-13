package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func handlerPull(head string) value.Map {
	return value.Map{"number": 1, "html_url": "https://github.com/o/r/pull/1", "user": value.Map{"id": 1}, "head": value.Map{"sha": head, "ref": "topic", "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": strings.Repeat("b", 40), "ref": "main", "repo": value.Map{"full_name": "o/r"}}}
}

func TestOwnershipRoutingPreservesWorkflowAncestors(t *testing.T) {
	loc := storage.Locations{Home: t.TempDir()}
	engine := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}
	accounts := 0
	r := Runtime{Engine: engine, Repository: engine.Repository, PR: "https://github.com/o/r/pull/1", API: decisionAPI(func(_ context.Context, _, path string, _ value.Map) (any, error) {
		switch path {
		case "repos/o/r/pulls/1":
			return handlerPull(strings.Repeat("a", 40)), nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case "user":
			accounts++
			if accounts > 1 {
				return nil, fmt.Errorf("routing repeated before recursion rejection")
			}
			return value.Map{"id": 1}, nil
		default:
			return nil, fmt.Errorf("unexpected API path %s", path)
		}
	})}
	r.Bind()
	fix := value.Map{"skill": "dk-workflows:dk-pr-fix", "options": value.Map{"tasks": []any{value.Map{"skill": "dk-workflows:dk-pr-iter"}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}
	request := Request{ID: "route", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-iter", Options: value.Map{"routes": value.Map{"own_pr": fix}}}}
	out, err := engine.Execute(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "recursive workflow invocation") || out.Complete || accounts != 1 {
		t.Fatal(out, err, accounts)
	}
}

func TestParallelPlansKeepRoutedAncestorsImmutable(t *testing.T) {
	loc := storage.Locations{Home: t.TempDir()}
	engine := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r", Concurrency: 2}
	reviewers := value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{}}}
	review := value.Map{"skill": "dk-workflows:dk-pr-review", "options": value.Map{"tasks": []any{value.Map{"parallel": []any{reviewers, reviewers}}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}
	request := Request{ID: "parallel-route", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-fix", Options: value.Map{"tasks": []any{review}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}}
	backing := []string{"dk-workflows:dk-pr-iter", "untouched-one", "untouched-two", "untouched-three"}
	before := strings.Join(backing, "/")
	ctx := context.WithValue(context.Background(), invocationAncestorsKey{}, backing[:1])
	out, err := engine.Execute(ctx, request)
	if err != nil || !out.Complete || strings.Join(backing, "/") != before {
		t.Fatal("parallel plans modified the routed ancestry backing array", out, err, backing)
	}
}
