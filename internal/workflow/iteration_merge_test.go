package workflow

import (
	"context"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestIterationMergeAdmission(t *testing.T) {
	t.Parallel()
	const pr = "https://github.com/o/r/pull/1"
	const ask = "Iterate and merge this PR."
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	grant := value.Map{"pr": pr, "authorize_merge": true, "instruction": ask, "method": "squash"}
	input := plugin.Input{Skill: "dk-workflows:dk-pr-iter", PR: pr, Request: ask, Directory: dir, Inputs: value.Map{"merge_after": grant}}
	for _, skill := range []string{input.Skill, fixOwner, incomingOwner} {
		copy := input
		copy.Skill = skill
		if _, err := plugin.Normalize(copy); err != nil {
			t.Fatal(err)
		}
	}
	for _, change := range []value.Map{{"method": "unknown"}, {"pr": pr + "2"}, {"authorize_merge": false}, {"instruction": "review only"}, {"approve_pr": true}} {
		copy := input
		copy.Inputs = value.Map{"merge_after": value.Merge(grant, change)}
		if _, err := plugin.Normalize(copy); err == nil {
			t.Fatal(change)
		}
	}
	var calls atomic.Int32
	runner := func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
		control, err := tasks.OpenWorkflow(loc, id, dir)
		if err != nil {
			return nil, err
		}
		e := &Engine{Lifecycle: control, Config: config.Loader{Locations: loc}, Repository: "github.com/o/r", Handlers: map[string]Handler{}}
		r := Runtime{Engine: e, PR: pr, Directory: dir, Locations: loc, Repository: e.Repository}
		e.mergeAfter = r.mergeAfter
		e.Handlers[in.Skill] = func(_ context.Context, req Request) (Outcome, error) {
			if req.Inputs["merge_after"] != nil || req.Invocation.Instructions != ask {
				return Outcome{}, errors.New("routed authority leaked or assignment lost")
			}
			if calls.Add(1) == 1 {
				return Outcome{}, errors.New("iteration interrupted")
			}
			return complete(req, value.Map{}), nil
		}
		req := Request{ID: id, Invocation: config.Invocation{Skill: in.Skill, Instructions: in.Request, Options: in.Options, Required: true}, Inputs: in.Inputs}
		out, err := e.Execute(ctx, req)
		return out.Report, err
	}
	ctx := t.Context()
	manager, err := plugin.New(ctx, loc, runner)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close(context.Background())
	accepted, err := manager.Start(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	for i, want := range []string{"iteration interrupted", "native GitHub API unavailable"} {
		if i > 0 {
			if _, err := manager.Resume(ctx, id, tasks.Continuation{Retry: true}); err != nil {
				t.Fatal(err)
			}
		}
		status, err := manager.Wait(ctx, id, 20*time.Second)
		if err != nil || !strings.Contains(value.String(status["error"]), want) || calls.Load() != int32(i+1) {
			t.Fatal(status, err, calls.Load())
		}
	}
}

func TestIterationMergeRecoveryIdentity(t *testing.T) {
	t.Parallel()
	grant := value.Map{"pr": "https://github.com/o/r/pull/1", "authorize_merge": true}
	pin := value.Map{"head": strings.Repeat("a", 40), "base": strings.Repeat("b", 40), "target": strings.Repeat("c", 40)}
	raw := iterationMergePayload(grant, pin)
	approved := value.Merge(raw, value.Map{"method": "squash", "publication_authority": value.Map{"run": "one", "intent": value.MustDigest(raw)}})
	op := value.Map{"status": "pending", "request": value.Map{"approved": approved}}
	got, status, err := retainedIterationMerge([]value.Map{op}, "one", grant)
	if err != nil || status != "pending" || !value.Equal(got, raw) {
		t.Fatal(got, status, err)
	}
	if got, _, err := retainedIterationMerge([]value.Map{op}, "other", grant); err != nil || got != nil {
		t.Fatal(got, err)
	}
	if _, _, err := retainedIterationMerge([]value.Map{op, op}, "one", grant); err == nil {
		t.Fatal("duplicate")
	}
	approved["head"] = pin["target"]
	if _, _, err := retainedIterationMerge([]value.Map{op}, "one", grant); err == nil {
		t.Fatal("retargeted")
	}
}

func TestIterationMergeRoutes(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{fixOwner, incomingOwner} {
		t.Run(owner, func(t *testing.T) {
			t.Parallel()
			e := &Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Repository: "github.com/o/r"}
			actor, key := 1, "own_pr"
			if owner == incomingOwner {
				actor, key = 2, "other_pr"
			}
			r := Runtime{Engine: e, Repository: e.Repository, PR: "https://github.com/o/r/pull/1", API: decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" {
					return nil, errors.New("unexpected write")
				}
				switch path {
				case "repos/o/r/pulls/1":
					return handlerPull(strings.Repeat("a", 40)), nil
				case "repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
				case "repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": strings.Repeat("a", 40)}}, nil
				case "user":
					return value.Map{"id": actor}, nil
				}
				return nil, errors.New(path)
			})}
			r.Bind()
			seen := false
			e.Handlers[owner] = func(ctx context.Context, req Request) (Outcome, error) {
				seen = true
				if req.Invocation.Instructions != "Iterate then merge.\n\nAdditional route instructions\nKeep scope." || req.Inputs["merge_after"] != nil || value.Obj(req.Inputs["ownership"])["pr"] != r.PR {
					t.Fatal(req)
				}
				return complete(req, value.Map{}), nil
			}
			route := value.Map{"skill": owner, "instructions": "Keep scope."}
			req := Request{ID: "root", combinedMerge: true, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-iter", Instructions: "Iterate then merge.", Options: value.Map{"routes": value.Map{key: route}}}}
			out, err := e.Execute(t.Context(), req)
			if err != nil || !seen || !out.Complete {
				t.Fatal(out, err)
			}
		})
	}
}
