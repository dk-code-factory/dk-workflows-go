package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func awaitRetainedDevelopmentStop(ctx context.Context, control *tasks.Workflow) (value.Map, error) {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		var stop value.Map
		if err := control.InspectPolicies(ctx, func(m value.Map) error {
			stop = value.Obj(value.Clone(m["go_initial_publication_stop"]))
			return nil
		}); err != nil {
			return nil, err
		}
		if stop != nil {
			return stop, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}

func TestDevelopmentHeldCapabilityStopsAfterTerminalRestoration(t *testing.T) {
	t.Parallel()
	for _, manual := range []bool{false, true} {
		for _, operation := range []string{"effect", "result", "validation"} {
			t.Run(fmt.Sprintf("manual=%t/%s", manual, operation), func(t *testing.T) {
				var x *initialFixture
				configure := func(x *initialFixture) {
					x.f.iterationOptions = developmentIterationOptions([]any{[]any{
						value.Map{"instructions": "Observe the current PR while the sibling is active.", "role": "reviewer"},
						value.Map{"instructions": "Hold the delivered implementation capability.", "role": "implementation"},
					}}, []any{})
				}
				if manual {
					x = configuredManualInitialFixture(t, false, configure)
				} else {
					x = newInitialFixture(t)
					configure(x)
				}
				var validations atomic.Int32
				previous := x.f.runtimeSetup
				x.f.runtimeSetup = func(r *Runtime) error {
					if err := previous(r); err != nil || r.PR == "" {
						return err
					}
					op := ValidationOperation{ID: "selected", Revision: "held-v1", Kind: TargetedTest, Effect: ValidationTestEffect, Paths: []string{"first.go"}, Tests: []SelectedTest{{Path: "first.go", Name: "TestSelected"}}, Execute: func(context.Context) (value.Map, error) {
						validations.Add(1)
						return value.Map{"selected": "TestSelected", "result": "pass"}, nil
					}}
					r.Validation = &ValidationBroker{Config: r.Engine.Config, Repository: r.Repository, Directory: r.Directory, Operations: []ValidationOperation{op}}
					return nil
				}
				var closed atomic.Bool
				x.readMutation = func(pr value.Map) error {
					if closed.Load() {
						pr["state"] = "closed"
					}
					return nil
				}
				held := make(chan struct{})
				type observation struct {
					stop      value.Map
					effect    any
					err       error
					canceled  bool
					unchanged bool
				}
				observed := make(chan observation, 1)
				x.f.nativeCall = func(ctx context.Context, id string, native agents.Request) error {
					if !strings.Contains(id, "/pr-iteration/own_pr/") {
						return nil
					}
					if strings.HasSuffix(id, "/0") {
						select {
						case <-held:
						case <-ctx.Done():
							return ctx.Err()
						}
						closed.Store(true)
						_, err := x.f.last.ObserveBoundary(ctx, "semantic")
						var lifecycle *github.LifecycleError
						if !errors.As(err, &lifecycle) || lifecycle.Code != "pr_closed" {
							return errors.Join(err, errors.New("actual closed PR was not observed"))
						}
						return err
					}
					var effect, validation *agents.Tool
					for i := range native.Agent.Tools {
						if native.Agent.Tools[i].Name == "run_validation" {
							validation = &native.Agent.Tools[i]
						}
						if native.Agent.Tools[i].Name == "apply_file_effect" {
							effect = &native.Agent.Tools[i]
						}
					}
					if effect == nil {
						return errors.New("sibling never received actual implementation capability")
					}
					close(held)
					// Persistence is the success observation. The independent deadline
					// bounds failure even when the live iteration has been canceled.
					wait, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					stop, err := awaitRetainedDevelopmentStop(wait, x.f.last.Engine.Lifecycle)
					if err != nil {
						return err
					}
					closed.Store(false)
					o := observation{stop: stop}
					before, err := x.f.last.Workspace.Snapshot(wait)
					if err != nil {
						return err
					}
					if operation == "validation" {
						if validation == nil {
							return errors.New("sibling never received selected validation capability")
						}
						o.effect, o.err = validation.Execute(wait, json.RawMessage(`{"operation":"selected"}`))
					}
					if operation == "effect" {
						raw, _ := json.Marshal(fileEffect{Kind: "add", Path: "held.go", Content: "package first\n", Mode: 0644})
						// A fresh caller context cannot revive original stopped authority.
						o.effect, o.err = effect.Execute(wait, raw)
					}
					after, snapshotErr := x.f.last.Workspace.Snapshot(wait)
					o.unchanged = snapshotErr == nil && value.Equal(before, after)
					if !o.unchanged {
						// Still publish actual tool/file evidence for the baseline.
						o.err = errors.Join(o.err, snapshotErr, errors.New("held callback changed source ownership after stop"))
					}
					// Persistence precedes cancellation. Observe actual channel delivery,
					// rather than requiring both to become visible at the same instant.
					select {
					case <-ctx.Done():
						o.canceled = true
					case <-wait.Done():
						o.err = errors.Join(o.err, wait.Err(), errors.New("retained stop did not cancel live sibling"))
					}
					observed <- o
					return o.err
				}
				var continuation *tasks.Continuation
				if manual {
					continuation = &tasks.Continuation{}
				}
				status, err := x.f.run(continuation)
				if err != nil || iterationReport(status)["iteration_complete"] != false {
					t.Fatal("terminal selected group did not remain incomplete", status, err)
				}
				var o observation
				select {
				case o = <-observed:
				default:
					t.Fatal("held sibling never observed the actual retained stop", status)
				}
				version := 1
				if manual {
					version = 2
				}
				if !value.Equal(o.stop["version"], version) || o.stop["request"] != x.f.id || o.stop["code"] != "pr_closed" {
					t.Fatal("wrong retained original stop", o.stop)
				}
				raw, readErr := os.ReadFile(filepath.Join(x.f.last.Directory, "held.go"))
				if operation == "effect" && (o.err == nil || !os.IsNotExist(readErr)) {
					t.Fatal("held capability applied after durable stop and same-PR restoration", string(raw), readErr, o.effect, o.err)
				}
				if operation == "validation" && (o.err == nil || validations.Load() != 0) {
					t.Fatal("held validation capability dispatched after stopped authority", o.effect, o.err, validations.Load())
				}
				if !o.unchanged || operation != "result" && (o.err == nil || !strings.Contains(o.err.Error(), "stopped")) {
					t.Fatal("held callback did not reject original stopped authority without source/ownership changes", o)
				}
				var row value.Map
				if err := x.f.last.Engine.Lifecycle.InspectPolicies(context.Background(), func(m value.Map) error {
					row = value.Obj(value.Clone(value.Obj(m["tasks"])[x.f.id+"/pr-iteration/own_pr/1"]))
					return nil
				}); err != nil || !value.Text(row["identity"]) || row["state"] != "blocked" && row["state"] != "interrupted" {
					t.Fatal("held SDK result accepted after retained stop", row, err)
				}
				if !o.canceled {
					t.Fatal("retained terminal observation did not cancel already running sibling")
				}
				creates, operations := 1, 2
				if manual {
					creates, operations = 0, 0
				}
				calls := value.Clone(x.f.calls)
				for i := 0; i < 2; i++ {
					status, err = x.f.run(&tasks.Continuation{})
					if err != nil || iterationReport(status)["iteration_complete"] == true || !value.Equal(calls, x.f.calls) || x.creates != creates || len(x.operations(t)) != operations {
						t.Fatal("restored original authority replayed work or publication", status, err, x.f.calls)
					}
					if err := x.f.last.Engine.Lifecycle.InspectPolicies(context.Background(), func(m value.Map) error {
						if !value.Equal(m["go_initial_publication_stop"], o.stop) {
							return errors.New("original stop bytes changed during resume")
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

func TestDevelopmentHeldCapabilityKeepsLiveAuthority(t *testing.T) {
	t.Parallel()
	for _, optional := range []bool{false, true} {
		t.Run(fmt.Sprintf("optional-error=%t", optional), func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.f.iterationOptions = developmentIterationOptions([]any{[]any{
				value.Map{"instructions": "Inspect without terminal lifecycle movement.", "role": "reviewer", "required": !optional},
				value.Map{"instructions": "Apply the admitted sibling effect.", "role": "implementation"},
			}}, []any{})
			held, failed := make(chan struct{}), make(chan struct{})
			x.f.beforeDevelop = func(r *Runtime) {
				if r.PR != "" && optional {
					r.Engine.ObserveFailure = func(_ context.Context, request Request, cause error) error {
						if strings.HasSuffix(request.ID, "/own_pr/0") {
							close(failed)
						}
						return cause
					}
				}
			}
			x.f.nativeCall = func(ctx context.Context, id string, native agents.Request) error {
				if !strings.Contains(id, "/pr-iteration/own_pr/") {
					return nil
				}
				if strings.HasSuffix(id, "/0") {
					select {
					case <-held:
					case <-ctx.Done():
						return ctx.Err()
					}
					if optional {
						return errors.New("ordinary optional inspection failure")
					}
					return nil
				}
				close(held)
				if optional {
					select {
					case <-failed:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				if err := ctx.Err(); err != nil {
					return errors.Join(err, errors.New("ordinary optional failure canceled live sibling"))
				}
				for _, tool := range native.Agent.Tools {
					if tool.Name == "apply_file_effect" {
						raw, _ := json.Marshal(fileEffect{Kind: "add", Path: "live.go", Content: "package first\n", Mode: 0644})
						_, err := tool.Execute(ctx, raw)
						return err
					}
				}
				return errors.New("live sibling lacks its actual effect capability")
			}
			status, err := x.f.run(nil)
			raw, readErr := os.ReadFile(filepath.Join(x.f.last.Directory, "live.go"))
			if err != nil || readErr != nil || string(raw) != "package first\n" || iterationReport(status)["iteration_complete"] != !optional || x.creates != 1 || len(x.operations(t)) != 2 {
				t.Fatal("live authority changed by nonterminal observation", status, err, string(raw), readErr)
			}
			if err := x.f.last.Engine.Lifecycle.InspectPolicies(context.Background(), func(m value.Map) error {
				if _, exists := m["go_initial_publication_stop"]; exists {
					return errors.New("ordinary optional error fabricated terminal stop")
				}
				if value.Obj(value.Obj(m["tasks"])[x.f.id+"/pr-iteration/own_pr/1"])["state"] != "succeeded" {
					return errors.New("live implementation completion was not retained")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
