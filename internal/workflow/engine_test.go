package workflow

import (
	"context"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type workerFunc func(context.Context, Request) (Outcome, error)

func (f workerFunc) Execute(ctx context.Context, r Request) (Outcome, error) { return f(ctx, r) }
func TestParallelSiblingFailureStillWaitsAndStopsDependents(t *testing.T) {
	t.Parallel()
	var completed atomic.Int32
	e := Engine{Concurrency: 2, Worker: workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
		if r.Invocation.Skill == "test:fail" {
			return Outcome{}, errors.New("failure")
		}
		time.Sleep(20 * time.Millisecond)
		completed.Add(1)
		return Outcome{Complete: true}, nil
	})}
	groups := [][]config.Invocation{{{Skill: "test:fail", Role: "reviewer", Required: true}, {Skill: "test:ok", Role: "reviewer", Required: true}}, {{Skill: "test:after", Role: "verifier", Required: true}}}
	outcomes, err := e.groups(context.Background(), Request{ID: "root"}, groups, nil)
	if err == nil || completed.Load() != 1 || len(outcomes) != 3 || outcomes[2].Complete || outcomes[2].Error == "" {
		t.Fatal(outcomes, err, completed.Load())
	}
}
func TestConfiguredOrderAndEmptyFinalizersAreDeterministic(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	loader := config.Loader{Locations: storage.Locations{Home: root, Env: func(s string) string { return filepath.Join(root, s) }}}
	var mu sync.Mutex
	var seen []string
	e := Engine{Config: loader, Repository: "github.com/o/r", Worker: workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
		mu.Lock()
		seen = append(seen, r.Invocation.Skill)
		mu.Unlock()
		return Outcome{Complete: true, Report: value.Map{"complete": true}}, nil
	})}
	r := Request{ID: "run", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-fix", Required: true, Options: value.Map{"tasks": []any{value.Map{"skill": "test:first", "role": "reviewer"}, value.Map{"skill": "test:second", "role": "verifier"}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}}
	o, err := e.Execute(context.Background(), r)
	if err != nil || !o.Complete || len(seen) != 2 || seen[0] != "test:first" || seen[1] != "test:second" {
		t.Fatal(o, err, seen)
	}
}
func TestNumericOwnership(t *testing.T) {
	t.Parallel()
	route, e := Route(99, "github.com", 1, []any{value.Map{"host": "github.com", "id": 99}})
	if e != nil || route != "own_pr" {
		t.Fatal(route, e)
	}
	if _, e = Route(0, "github.com", 1, nil); e == nil {
		t.Fatal("accepted unverified identity")
	}
}

func TestOptionalFailureDoesNotBlockRequiredDependents(t *testing.T) {
	t.Parallel()
	e := Engine{Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		if r.Invocation.Skill == "test:optional" {
			return Outcome{}, errors.New("unavailable optional result")
		}
		return Outcome{Complete: true}, nil
	})}
	groups := [][]config.Invocation{{{Skill: "test:optional", Role: "reviewer", Required: false}}, {{Skill: "test:required", Role: "verifier", Required: true}}}
	outcomes, err := e.groups(context.Background(), Request{ID: "run"}, groups, nil)
	if err != nil || len(outcomes) != 2 || !aggregate("run", outcomes).Complete || outcomes[0].Error == "" {
		t.Fatal(outcomes, err)
	}
}
