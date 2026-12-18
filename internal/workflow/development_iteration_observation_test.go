package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDevelopmentDraftIndependentAlternativesRemainSelected(t *testing.T) {
	t.Parallel()
	for _, selected := range []string{"default", "custom"} {
		t.Run(selected, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			opts := value.Map{"tasks": []any{value.Map{"instructions": "Inspect selected implementation.", "role": "reviewer"}}, "finalizers": []any{}, "simplification": value.Map{"enabled": false}}
			if selected == "custom" {
				opts["alternatives"] = value.Map{"enabled": true, "review_skill": "dk-workflows:dk-plain-english"}
			}
			x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"skill": "dk-workflows:dk-pr-review", "options": opts}}, []any{})
			status, err := x.f.run(nil)
			if err != nil {
				t.Fatal(status, err)
			}
			root := x.f.id + "/pr-iteration/own_pr/0/"
			if selected == "default" {
				if iterationReport(status)["iteration_complete"] != false || !strings.Contains(value.String(status["error"]), "dk-pr-alternatives") || x.f.calls[root+"0"] != 0 {
					t.Fatal("enabled unavailable PR comparison was omitted", status, x.f.calls)
				}
			} else if iterationReport(status)["iteration_complete"] != true || x.f.calls[root+"0"] != 1 || x.f.calls[root+"1"] != 1 {
				t.Fatal("configured independent comparison did not execute", status, x.f.calls)
			}
		})
	}
}

func TestDevelopmentDraftChildTerminalObservationSurvivesAggregation(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"optional-closed", "optional-merged", "optional-deleted", "optional-observer-terminal", "mixed-terminal-last", "mixed-terminal-first"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			optional := strings.HasPrefix(scenario, "optional")
			leaf := value.Map{"instructions": "Inspect current implementation.", "role": "reviewer", "required": !optional}
			selected := []any{leaf, value.Map{"instructions": "Inspect only if original authority remains live.", "role": "reviewer", "required": false}}
			if !optional {
				selected = []any{[]any{leaf, value.Clone(leaf)}}
			}
			x.f.iterationOptions = developmentIterationOptions(selected, []any{})
			var mu sync.Mutex
			observed, unavailable := false, false
			entered := 0
			bothEntered := make(chan struct{})
			x.f.beforeDevelop = func(r *Runtime) {
				if r.PR == "" {
					return
				}
				before := r.Engine.BeforeWorkspace
				if scenario == "optional-observer-terminal" {
					r.Engine.ObserveFailure = func(ctx context.Context, request Request, _ error) error {
						if request.ID != x.f.id+"/pr-iteration/own_pr/0" {
							return nil
						}
						mu.Lock()
						defer mu.Unlock()
						open := value.Clone(x.created).(value.Map)
						x.created["state"] = "closed"
						err := before(ctx, request)
						x.created = open
						var lifecycle *github.LifecycleError
						observed = errors.As(err, &lifecycle) && lifecycle.Code == "pr_closed"
						return fmt.Errorf("old observer terminal: %w", err)
					}
				}
				r.Engine.BeforeWorkspace = func(ctx context.Context, request Request) error {
					root := x.f.id + "/pr-iteration/own_pr/"
					if request.ID != root+"0" && (optional || request.ID != root+"1") {
						return before(ctx, request)
					}
					if !optional {
						mu.Lock()
						entered++
						if entered == 2 {
							close(bothEntered)
						}
						mu.Unlock()
						select {
						case <-bothEntered:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					mu.Lock()
					defer mu.Unlock()
					terminalID := root + "0"
					if scenario == "mixed-terminal-last" {
						terminalID = root + "1"
					}
					if request.ID != terminalID {
						unavailable = true
						return &github.LifecycleError{Code: "lifecycle_unavailable", Err: errors.New("selected sibling unavailable")}
					}
					if scenario == "optional-observer-terminal" {
						return errors.New("selected child reached old observer boundary")
					}
					open := value.Clone(x.created).(value.Map)
					switch scenario {
					case "optional-merged":
						x.created["state"], x.created["merged"] = "closed", true
					case "optional-deleted":
						value.Obj(x.created["head"])["repo"] = nil
					default:
						x.created["state"] = "closed"
					}
					err := before(ctx, request)
					x.created = open
					var lifecycle *github.LifecycleError
					observed = errors.As(err, &lifecycle) && lifecycle.Code != "lifecycle_unavailable"
					return err
				}
			}
			status, err := x.f.run(nil)
			if err != nil || !observed || !optional && !unavailable || iterationReport(status)["iteration_complete"] != false {
				t.Fatal("did not reach actual selected child errors", status, err, observed, unavailable)
			}
			if optional && x.f.calls[x.f.id+"/pr-iteration/own_pr/1"] != 0 {
				t.Fatal("later selected work revived stopped authority", x.f.calls)
			}
			before := value.Clone(x.f.calls)
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || !value.Equal(before, x.f.calls) || !strings.Contains(value.String(status["error"]), "original initial publication stopped") {
					t.Fatal("child terminal authority was erased", status, err, before, x.f.calls)
				}
			}
		})
	}
}

func TestDevelopmentDraftBudgetCallbackFailureRetiresOwner(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Review current code within the original budget.", "role": "reviewer"}}, []any{})
	if status, err := x.f.run(nil); err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal(status, err)
	}
	setup := x.f.runtimeSetup
	var original []byte
	var path string
	reached := make(chan struct{})
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := setup(r); err != nil {
			return err
		}
		owner, err := tasks.NewImplementationStore(x.f.loc, r.Repository, "", r.Directory)
		if err != nil {
			return err
		}
		path = owner.Manifest()
		original, err = os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := storage.Atomic(path, []byte("{broken budget fixture")); err != nil {
			return err
		}
		defer close(reached)
		return developmentIterationConsumedBudget(x, r)
	}
	m := x.f.manager()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := m.Resume(ctx, x.f.id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reached:
	case <-ctx.Done():
		t.Fatal("failing callback was not entered", ctx.Err())
	}
	control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	joined, err := storage.Lock(ctx, filepath.Join(control.Root, ".lock"))
	if err != nil {
		t.Fatal("returned callback failed to finish its owned generation", err)
	}
	joined()
	if err := m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := storage.Atomic(path, original); err != nil {
		t.Fatal(err)
	}
	unlock, err := storage.TryLockExisting(filepath.Join(control.Root, ".lock"))
	if err != nil {
		t.Fatal("returned callback failure did not retire accepted owner", err)
	}
	unlock()
	status, err := m.StatusContext(ctx, x.f.id)
	if err != nil || !strings.Contains(value.String(status["error"]), "damaged JSON") || status["state"] == "running" || status["state"] == "queued" {
		t.Fatal("callback error was not retained through owner retirement", status, err)
	}
}

func TestDevelopmentDraftFailureHooksRestoreAndKeepErrors(t *testing.T) {
	t.Parallel()
	for _, failure := range []bool{false, true} {
		name := "success"
		if failure {
			name = "callback-failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect selected code.", "role": "reviewer"}}, []any{})
			var before func(context.Context, Request) error
			var observe func(context.Context, Request, error) error
			observations, restored := 0, false
			x.f.beforeDevelop = func(r *Runtime) {
				if r.PR == "" {
					return
				}
				original := r.Engine.BeforeWorkspace
				before = func(ctx context.Context, request Request) error {
					if failure && request.ID == x.f.id+"/pr-iteration/own_pr/0" {
						return errors.New("original selected child failure")
					}
					return original(ctx, request)
				}
				observe = func(_ context.Context, request Request, cause error) error {
					observations++
					if !strings.Contains(cause.Error(), "original selected child failure") {
						return errors.New("observer lost original child error")
					}
					if isComposite(request.Invocation.Skill) || request.Invocation.Skill == "dk-workflows:dk-pr-iter" {
						return fmt.Errorf("retained observer callback failure: %w", cause)
					}
					return errors.New("retained observer callback failure")
				}
				r.Engine.BeforeWorkspace, r.Engine.ObserveFailure = before, observe
			}
			x.f.afterDevelop = func(r *Runtime, _ Outcome) error {
				if r.PR == "" {
					return nil
				}
				restored = reflect.ValueOf(r.Engine.BeforeWorkspace).Pointer() == reflect.ValueOf(before).Pointer() && reflect.ValueOf(r.Engine.ObserveFailure).Pointer() == reflect.ValueOf(observe).Pointer()
				if !restored {
					return errors.New("development continuation did not restore original hooks")
				}
				return nil
			}
			status, err := x.f.run(nil)
			if err != nil || !restored || iterationReport(status)["iteration_complete"] != !failure {
				t.Fatal(status, err, restored)
			}
			if failure && (observations == 0 || !strings.Contains(value.String(status["error"]), "original selected child failure") || !strings.Contains(value.String(status["error"]), "retained observer callback failure")) {
				t.Fatal("callback failures were lost", status, observations)
			}
			if failure && strings.Count(value.String(status["error"]), "original selected child failure") != 1 {
				t.Fatal("failure observer duplicated original cause", status["error"])
			}
		})
	}
}
