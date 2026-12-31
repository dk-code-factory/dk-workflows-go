package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestTaskRolesFollowTheirResponsibilitiesInsteadOfTheirParent(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		seen[r.Invocation.Skill] = r.Role
		return Outcome{Complete: true}, nil
	}))
	e.BeforeLeaf = func(_ context.Context, r Request) (Request, error) {
		if r.Role == "" || r.Role == "worker" {
			t.Fatal("leaf hook did not receive its resolved role", r)
		}
		return r, nil
	}
	request := Request{ID: "plan", Role: "implementation", Invocation: config.Invocation{
		Skill: "dk-workflows:dk-pr-fix", Options: value.Map{
			"tasks": []any{
				"dk-workflows:dk-pr-feedback-address",
				"dk-workflows:dk-code-simplify",
				value.Map{"skill": "test:custom", "role": "verifier"},
			},
			"finalizers":   []any{"dk-workflows:dk-pr-description"},
			"alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false},
		},
	}}
	out, err := e.Execute(context.Background(), request)
	want := map[string]string{
		"dk-workflows:dk-pr-feedback-address": "implementation",
		"dk-workflows:dk-code-simplify":       "reviewer",
		"test:custom":                         "verifier", "dk-workflows:dk-pr-description": "pr-description-author",
	}
	if err != nil || !out.Complete || !reflect.DeepEqual(seen, want) {
		t.Fatal(out, err, seen)
	}
}

func TestUnknownReviewerNamesReceiveDecisionContextInEveryPhase(t *testing.T) {
	t.Parallel()
	for _, parentRole := range []string{"", "implementation", "pr-review-coordinator"} {
		t.Run("parent-"+parentRole, func(t *testing.T) {
			t.Parallel()
			calls := 0
			e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
				calls++
				if r.Role != "reviewer" || r.Inputs["repository_decisions"] == nil {
					t.Fatal("reviewer missed its role or decisions", r)
				}
				return Outcome{Complete: true}, nil
			}))
			e.BeforeLeaf = func(_ context.Context, r Request) (Request, error) {
				if !decisionDependent(r) {
					t.Fatal("custom reviewer bypassed decision selection", r)
				}
				r.Inputs = value.Merge(r.Inputs, value.Map{"repository_decisions": value.Map{"commitments": []any{}}})
				return r, nil
			}
			request := Request{ID: "review", Role: parentRole, Invocation: config.Invocation{
				Skill: "dk-workflows:dk-pr-reviewers-run", Options: value.Map{
					"execution": "sequential", "reviewers": []any{
						value.Map{"skill": "custom:architecture", "schedule": "start"},
						value.Map{"instructions": "Inspect correctness", "schedule": "each_cycle"},
						value.Map{"skill": "custom:coverage", "schedule": "end"},
						value.Map{"skill": "custom:boundaries", "schedule": "both"},
					},
				},
			}}
			if out, err := e.Execute(context.Background(), request); err != nil || !out.Complete || calls != 5 {
				t.Fatal(out, err, calls)
			}
		})
	}
}

func TestRoleErrorsBlockTheWholePlanBeforeAnyWork(t *testing.T) {
	t.Parallel()
	for _, bad := range []any{
		value.Map{"instructions": "Missing purpose"},
		value.Map{"skill": "custom:unknown"},
		value.Map{"instructions": "Generic purpose", "role": "worker"},
	} {
		calls := 0
		e := reviewerEngine(t, workerFunc(func(context.Context, Request) (Outcome, error) {
			calls++
			return Outcome{Complete: true}, nil
		}))
		request := Request{ID: "plan", Role: "implementation", Invocation: config.Invocation{
			Skill: "dk-workflows:dk-pr-fix", Options: value.Map{
				"tasks": []any{"dk-workflows:dk-code-simplify", bad}, "finalizers": []any{},
				"alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false},
			},
		}}
		if _, err := e.Execute(context.Background(), request); err == nil || !strings.Contains(err.Error(), "role") || calls != 0 {
			t.Fatal("invalid later task allowed earlier work", err, calls)
		}
	}
}

func TestReviewerCannotRequestImplementationRole(t *testing.T) {
	t.Parallel()
	calls := 0
	e := reviewerEngine(t, workerFunc(func(context.Context, Request) (Outcome, error) {
		calls++
		return Outcome{Complete: true}, nil
	}))
	request := Request{Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-reviewers-run", Options: value.Map{
		"reviewers": []any{value.Map{"skill": "custom:checker", "role": "implementation"}},
	}}}
	if _, err := e.Execute(context.Background(), request); err == nil || calls != 0 {
		t.Fatal("reviewer acquired an implementation role", err, calls)
	}
}

func TestCustomSimplificationReviewerHasAControllerAssignedRole(t *testing.T) {
	t.Parallel()
	for _, explicit := range []string{"", "implementation"} {
		calls := 0
		e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
			calls++
			if r.Role != "reviewer" || !strings.Contains(r.Invocation.Instructions, "within changed hunks") || !strings.Contains(r.Invocation.Instructions, "Assess simplification opportunities") {
				t.Fatal("simplification reviewer missed its role or governing instructions", r)
			}
			return Outcome{Complete: true}, nil
		}))
		reviewer := value.Map{"skill": "custom:assessment", "instructions": "Assess simplification opportunities"}
		if explicit != "" {
			reviewer["role"] = explicit
		}
		request := Request{ID: "simplify", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-fix", Options: value.Map{
			"tasks":      []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{}}}},
			"finalizers": []any{}, "alternatives": value.Map{"enabled": false},
			"simplification": value.Map{"enabled": true, "reviewer": reviewer},
		}}}
		out, err := e.Execute(context.Background(), request)
		if explicit == "" && (err != nil || !out.Complete || calls != 1) {
			t.Fatal(out, err, calls)
		}
		if explicit != "" && (err == nil || calls != 0) {
			t.Fatal("simplification reviewer acquired implementation role", err, calls)
		}
	}
}

func TestNativeRoleIsResolvedBeforeToolsPromptAndReceipts(t *testing.T) {
	t.Parallel()
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			calls, tools, prepared, receipts := 0, 0, 0, 0
			w := SDKWorker{Provider: provider, Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}},
				Backend: leafBackend(func(_ context.Context, r agents.Request) (agents.Response, error) {
					calls++
					payload, err := value.Object([]byte(r.Prompt[strings.Index(r.Prompt, "{"):]))
					if err != nil || payload["role"] != "reviewer" || !strings.Contains(r.Agent.Instructions, "Your assigned role is reviewer.") {
						t.Fatal("native agent did not receive role", err, r.Prompt)
					}
					return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[]}`}, nil
				}),
				Tools: func(r Request) ([]agents.Tool, error) {
					tools++
					if r.Role != "reviewer" {
						t.Fatal("tool selection did not receive role", r.Role)
					}
					return nil, nil
				},
				OnPrepared: func(r Request, _ agents.AgentConfig, _ string) error {
					prepared++
					if r.Role != "reviewer" {
						t.Fatal("preparation did not receive role", r.Role)
					}
					return nil
				},
				OnResult: func(r Request, _ agents.Result) error {
					receipts++
					if r.Role != "reviewer" {
						t.Fatal("receipt did not receive role", r.Role)
					}
					return nil
				},
			}
			request := Request{ID: "review", Invocation: config.Invocation{Skill: "dk-workflows:dk-code-simplify", Options: value.Map{}}}
			if out, err := w.Execute(context.Background(), request); err != nil || !out.Complete || calls != 1 || tools != 1 || prepared != 1 || receipts != 1 {
				t.Fatal(out, err, calls, tools, prepared, receipts)
			}
		})
	}
}

func TestRolelessNativeAndManagedCallsNeverStartOrCapture(t *testing.T) {
	t.Parallel()
	for _, request := range []Request{
		{Invocation: config.Invocation{Instructions: "Unknown purpose"}},
		{Role: "worker"},
		{Invocation: config.Invocation{Skill: "custom:unknown"}},
		{Role: "reviewer", Invocation: config.Invocation{Role: "implementation"}},
	} {
		backend := &preparationBackend{}
		w := SDKWorker{Backend: backend, Provider: agents.Codex}
		if _, _, err := w.Prepare(context.Background(), request); err == nil {
			t.Fatal("invalid role prepared")
		}
		if _, err := w.Execute(context.Background(), request); err == nil || backend.starts != 0 || backend.calls != 0 {
			t.Fatal("invalid role reached native initialization", err, backend)
		}
		managed, calls := retainedFixture(t)
		captures := 0
		managed.Spec = func(context.Context, Request) (value.Map, error) {
			captures++
			return nil, nil
		}
		if _, err := managed.Execute(context.Background(), request); err == nil || captures != 0 || *calls != 0 {
			t.Fatal("invalid role captured or claimed", err, captures, *calls)
		}
	}
}
