package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func developmentIterationOptions(tasks, finalizers []any) value.Map {
	fix := value.Map{"skill": "dk-workflows:dk-pr-fix", "options": value.Map{"tasks": tasks, "finalizers": finalizers, "alternatives": value.Map{"enabled": true}, "simplification": value.Map{"enabled": false}}}
	return value.Map{"routes": value.Map{"own_pr": fix}}
}

func iterationReport(status value.Map) value.Map {
	return value.Obj(value.Obj(status["result"])["report"])
}

func TestDevelopmentDraftAutomaticallyRunsSelectedIterationAndFinalizers(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect the published implementation.", "role": "reviewer"}}, []any{value.Map{"instructions": "Verify selected completion evidence.", "role": "verifier"}})
	observedAssociation := false
	x.f.semanticResult = func(id string, report value.Map) (value.Map, error) {
		if strings.Contains(id, "/pr-iteration/") {
			if err := requireDevelopmentIterationAssociation(x, x.creates); err != nil {
				return nil, err
			}
			observedAssociation = true
		}
		return report, nil
	}
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true || iterationReport(status)["prerequisite"] != "readiness" || !observedAssociation {
		t.Fatal("selected real iteration not completed", status, err, x.f.calls)
	}
	root := x.f.id + "/pr-iteration/own_pr"
	if x.f.calls[root+"/0"] != 1 || x.f.calls[root+"/finalizers/0"] != 1 || x.created["draft"] != true || iterationReport(status)["ready"] != false || status["state"] != "blocked" {
		t.Fatal(status, x.f.calls)
	}
	before := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(before, x.f.calls) || x.creates != 1 || len(x.operations(t)) != 2 {
		t.Fatal("unchanged continuation repeated originals", status, err, before, x.f.calls)
	}
}

func TestDevelopmentDraftSelectedMissingAndIncompleteObligations(t *testing.T) {
	t.Parallel()
	for _, obligation := range []string{"iteration", "optional", "finalizer", "unavailable", "findings"} {
		t.Run(obligation, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			leaf := value.Map{"instructions": "Check exact current implementation.", "role": "reviewer"}
			final := value.Map{"instructions": "Check final obligations.", "role": "verifier"}
			if obligation == "optional" {
				leaf["required"] = false
			}
			if obligation == "unavailable" {
				// Publication now has its verified Go journal contract. Review posting
				// still requires a controller and cannot fall back to a native leaf.
				final = value.Map{"skill": "dk-workflows:dk-pr-review-post"}
			}
			x.f.iterationOptions = developmentIterationOptions([]any{leaf}, []any{final})
			x.f.semanticReport = func(id string, report value.Map) value.Map {
				if !strings.Contains(id, "/pr-iteration/") {
					return report
				}
				if obligation == "finalizer" && strings.Contains(id, "/finalizers/") || (obligation == "iteration" || obligation == "optional") && !strings.Contains(id, "/finalizers/") {
					report["complete"] = false
				}
				if obligation == "findings" {
					report["findings"] = []any{value.Map{"description": "Unresolved current concern"}}
				}
				return report
			}
			status, err := x.f.run(nil)
			if err != nil || initialReport(status)["initial_publication_complete"] != true || iterationReport(status)["iteration_complete"] != false || iterationReport(status)["ready"] != false || x.created["draft"] != true || x.creates != 1 || status["state"] != "blocked" {
				t.Fatal(status, err, x.f.calls)
			}
			if obligation == "unavailable" && (x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 0 || !strings.Contains(value.String(status["error"]), "deterministic handler required for dk-workflows:dk-pr-review-post; no native work was started")) {
				t.Fatal("unavailable selected finalizer was ignored by preflight", x.f.calls)
			}
		})
	}
}

func TestDevelopmentDraftIterationAppliesManagedEffects(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Apply the selected follow-up fix.", "role": "implementation"}, value.Map{"instructions": "Review the applied follow-up.", "role": "reviewer"}}, []any{})
	x.f.iterationEffects = []fileEffect{{Kind: "add", Path: "followup.go", Content: "package first\n", Mode: 0644}}
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal(status, err, x.f.calls)
	}
	if raw, err := os.ReadFile(filepath.Join(x.f.last.Directory, "followup.go")); err != nil || string(raw) != "package first\n" {
		t.Fatal("real selected implementation did not apply", string(raw), err)
	}
	// A follow-up edit does not reuse the original commit/publication proof as
	// readiness. This first-draft controller never publishes that later edit.
	if x.creates != 1 || iterationReport(status)["ready"] != false || x.created["draft"] != true || x.f.calls[x.f.id+"/implementation"] != 1 {
		t.Fatal(status)
	}
	manifest, err := x.f.last.Effects.Read()
	if err != nil || len(value.Obj(manifest["entries"])) == 0 {
		t.Fatal("missing original post-draft task evidence", manifest, err)
	}
	if err = x.f.last.Workspace.Check(context.Background(), "acceptance"); err != nil {
		t.Fatal("managed follow-up lost ownership", err)
	}
}

func TestDevelopmentDraftPublicationRecoveryContinuesActualIteration(t *testing.T) {
	t.Parallel()
	for _, window := range []string{"push", "create"} {
		t.Run(window, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect recovered publication.", "role": "reviewer"}}, []any{})
			fired := false
			x.f.beforeDevelop = func(r *Runtime) {
				r.initialPublicationFault = func(phase string) error {
					if !fired && phase == "after-native-result" && (window == "push" && x.creates == 0 || window == "create" && x.creates == 1) {
						fired = true
						return errors.New("original native result retained; interrupt before receipt")
					}
					return nil
				}
			}
			status, err := x.f.run(nil)
			if err != nil || !fired || initialReport(status)["initial_publication_complete"] == true || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 0 {
				t.Fatal(status, err, x.f.calls)
			}
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || iterationReport(status)["iteration_complete"] != true || x.creates != 1 || x.f.calls[x.f.id+"/implementation"] != 1 || x.f.calls[x.f.id+"/commit-preparation"] != 1 || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 1 {
					t.Fatal("recovery failed to continue same PR without replay", status, err, x.f.calls)
				}
			}
		})
	}
}

func TestDevelopmentDraftSelectedValidationRemainsControllerOwned(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"pass", "fail", "broad", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.f.iterationValidation = "selected"
			x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Run the selected validation capability and report its result.", "role": "implementation"}, value.Map{"instructions": "Review the validated source.", "role": "reviewer"}}, []any{})
			calls := 0
			previous := x.f.runtimeSetup
			x.f.runtimeSetup = func(r *Runtime) error {
				if err := previous(r); err != nil {
					return err
				}
				if mode == "unavailable" || r.PR == "" {
					return nil
				}
				op := ValidationOperation{ID: "selected", Revision: "v1", Kind: TargetedTest, Effect: ValidationTestEffect, Paths: []string{"first.go"}, Tests: []SelectedTest{{Path: "first.go", Name: "TestSelected"}}, Execute: func(context.Context) (value.Map, error) {
					calls++
					if mode == "fail" {
						return nil, errors.New("selected regression failed")
					}
					return value.Map{"selected": "TestSelected", "result": "pass"}, nil
				}}
				if mode == "broad" {
					op.Kind, op.Effect, op.Tests = BroadSuite, ValidationReadOnly, nil
				}
				r.Validation = &ValidationBroker{Config: r.Engine.Config, Repository: r.Repository, Directory: r.Directory, Operations: []ValidationOperation{op}}
				return nil
			}
			status, err := x.f.run(nil)
			if err != nil || iterationReport(status)["iteration_complete"] != (mode == "pass") || x.creates != 1 || x.created["draft"] != true || iterationReport(status)["ready"] != false {
				t.Fatal(status, err, calls)
			}
			want := 0
			if mode == "pass" || mode == "fail" {
				want = 1
			}
			if calls != want {
				t.Fatal("validation bypassed selected controller/profile", calls, want, status)
			}
		})
	}
}

func TestDevelopmentDraftOriginalHumanGateBlocksSelectedEffect(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Apply the follow-up fix under original gates.", "role": "implementation"}}, []any{})
	x.f.iterationEffects = []fileEffect{{Kind: "add", Path: "followup.go", Content: "package first\n", Mode: 0644}}
	x.f.additionalPolicies = []policies.Policy{{ID: "followup", Source: policies.Source{Kind: "request", Quote: "Ask before implementation changes."}, Instruction: "Ask before implementation changes.", Scope: policies.Scope{Modes: []string{"implementation"}, Paths: []decisions.Selector{{Kind: "file", Path: "followup.go"}}}, Interpretation: "structured"}}
	status, err := x.f.run(nil)
	if err != nil || x.creates != 1 || iterationReport(status)["iteration_complete"] != false || x.created["draft"] != true {
		t.Fatal(status, err)
	}
	if _, err = os.Stat(filepath.Join(x.f.last.Directory, "followup.go")); !os.IsNotExist(err) {
		t.Fatal("original gate failed to withhold actual effect", err)
	}
	state, err := policies.Read(context.Background(), x.f.last.Engine.Lifecycle)
	if err != nil {
		t.Fatal(err)
	}
	questions := []policies.Question{}
	for _, q := range state.Questions {
		if q.Answer == nil {
			questions = append(questions, q)
		}
	}
	if len(questions) != 1 {
		t.Fatal("original scoped question missing or duplicated", questions, status)
	}
	before := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || !value.Equal(before, x.f.calls) || x.creates != 1 {
		t.Fatal("silence replayed semantic work or publication", status, err, before, x.f.calls)
	}
}

func TestDevelopmentDraftIterationRechecksLifecycleAndPermission(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"closed", "ready", "permission", "unavailable"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect current code.", "role": "reviewer"}}, []any{})
			x.f.semanticReport = func(id string, report value.Map) value.Map {
				if strings.Contains(id, "/pr-iteration/") {
					switch change {
					case "closed":
						x.created["state"] = "closed"
					case "ready":
						x.created["draft"] = false
					case "permission":
						x.deny = true
					case "unavailable":
						x.unavailable = true
					}
				}
				return report
			}
			status, err := x.f.run(nil)
			if err != nil || x.creates != 1 || iterationReport(status)["iteration_complete"] != false || iterationReport(status)["ready"] != false || status["state"] != "blocked" {
				t.Fatal(status, err, x.f.calls)
			}
		})
	}
}

func TestDevelopmentDraftExposedPluginStartsAndResumesSameIteration(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	var entries atomic.Int32
	x.f.beforeDevelop = func(r *Runtime) {
		if r.PR != "" {
			entries.Add(1)
		}
	}
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect published code through the selected route.", "role": "reviewer"}}, []any{value.Map{"instructions": "Check final evidence.", "role": "verifier"}})
	m := x.f.manager()
	// This server spans two complete generations. Give each the same
	// observation allowance as the direct manager fixture. Individual MCP
	// waits retain the production limit.
	ctx, cancel := context.WithTimeout(t.Context(), 2*x.f.observationTimeout)
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := plugin.Serve(ctx, inR, outW, m)
		_ = outW.Close()
		done <- err
	}()
	defer func() {
		_ = inW.Close()
		_ = outR.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("original plugin server did not retire")
		}
	}()
	decoder := json.NewDecoder(outR)
	decoder.UseNumber()
	if err := json.NewEncoder(inW).Encode(value.Map{"jsonrpc": "2.0", "id": "init", "method": "initialize", "params": value.Map{"protocolVersion": "2025-06-18", "capabilities": value.Map{}, "clientInfo": value.Map{"name": "development-fixture", "version": "1"}}}); err != nil {
		t.Fatal(err)
	}
	var initialized value.Map
	if err := decoder.Decode(&initialized); err != nil || value.Obj(initialized["result"])["protocolVersion"] != "2025-06-18" {
		t.Fatal(initialized, err)
	}
	if err := json.NewEncoder(inW).Encode(value.Map{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		t.Fatal(err)
	}
	sequence := 0
	call := func(name string, args any) value.Map {
		t.Helper()
		sequence++
		requestID := fmt.Sprintf("%s-%d", name, sequence)
		if err := json.NewEncoder(inW).Encode(value.Map{"jsonrpc": "2.0", "id": requestID, "method": "tools/call", "params": value.Map{"name": name, "arguments": args}}); err != nil {
			t.Fatal(err)
		}
		var reply value.Map
		if err := decoder.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		result := value.Obj(reply["result"])
		if reply["id"] != requestID || result["isError"] == true || reply["error"] != nil {
			t.Fatal(reply)
		}
		return value.Obj(result["structuredContent"])
	}
	status := call("start_workflow", plugin.Input{Skill: config.DevelopSkill, Directory: x.f.dir, Request: "Implement https://github.com/o/r/issues/7.", ManagedWorkspace: true, Development: &plugin.DevelopmentOptions{Issue: "https://github.com/o/r/issues/7", LinkPR: true, InitialPublication: x.f.publication}, Validation: &config.ValidationOptions{BroadLocation: "ci"}})
	id := value.String(status["id"])
	waitForRetirement := func(status value.Map) value.Map {
		t.Helper()
		for status["state"] == "queued" || status["state"] == "running" {
			status = call("wait_workflow", value.Map{"id": id, "wait_seconds": 20})
		}
		// A terminal response can precede release of the workflow lock.
		// Wait before inspecting fixture effects or starting another generation.
		control, err := tasks.OpenWorkflow(x.f.loc, id, "")
		if err != nil {
			t.Fatal(err)
		}
		unlock, err := storage.Lock(ctx, filepath.Join(control.Root, ".lock"))
		if err != nil {
			t.Fatal(err)
		}
		unlock()
		return status
	}
	status = waitForRetirement(status)
	if iterationReport(status)["iteration_complete"] != true || x.creates != 1 || value.Obj(status["development_pr"])["url"] != "https://github.com/o/r/pull/9" || status["pr"] != "" {
		t.Fatal("exposed develop transport stopped before actual iteration", status, x.f.calls)
	}
	if entries.Load() != 1 {
		t.Fatal("first linked transport entry missing", entries.Load())
	}
	before := value.Clone(x.f.calls)
	status = call("resume_workflow", value.Map{"id": id})
	status = waitForRetirement(status)
	if entries.Load() != 2 || iterationReport(status)["iteration_complete"] != true || !value.Equal(before, x.f.calls) || x.creates != 1 || status["id"] != id {
		t.Fatal("exposed resume replaced original work", status, before, x.f.calls)
	}
}

func TestDevelopmentDraftInterruptedEffectReconcilesOriginalPRSubject(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Apply the follow-up change.", "role": "implementation"}}, []any{})
	x.f.iterationEffects = []fileEffect{{Kind: "add", Path: "followup.go", Content: "package first\n", Mode: 0644}}
	fired := false
	x.f.beforeDevelop = func(r *Runtime) {
		if r.PR != "" {
			x.f.implementationFault = func(phase string) error {
				if phase == "after-application" && !fired {
					fired = true
					return errors.New("interrupt after original PR file effect")
				}
				return nil
			}
		}
	}
	status, err := x.f.run(nil)
	if err != nil || !fired || x.creates != 1 || iterationReport(status)["iteration_complete"] != false {
		t.Fatal(status, err, x.f.calls)
	}
	path := filepath.Join(x.f.last.Directory, "followup.go")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal("original interrupted effect absent", err)
	}
	calls := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	after, statErr := os.Stat(path)
	if err != nil || statErr != nil || !os.SameFile(before, after) || !value.Equal(calls, x.f.calls) || x.creates != 1 || iterationReport(status)["ready"] != false {
		t.Fatal("PR effect recovery replayed or replaced original work", status, err, statErr, calls, x.f.calls)
	}
	if err = x.f.last.Workspace.Check(context.Background(), "acceptance"); err != nil {
		t.Fatal("PR subject was not reconciled before workspace admission", err)
	}
}

func TestDevelopmentDraftTerminalIterationObservationSurvivesRestoration(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"closed", "merged", "deleted"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect current implementation.", "role": "reviewer"}}, []any{})
			var original value.Map
			x.f.semanticReport = func(id string, report value.Map) value.Map {
				if strings.Contains(id, "/pr-iteration/") {
					original = value.Clone(x.created).(value.Map)
					switch change {
					case "closed":
						x.created["state"] = "closed"
					case "merged":
						x.created["state"], x.created["merged"] = "closed", true
					case "deleted":
						value.Obj(x.created["head"])["repo"] = nil
					}
				}
				return report
			}
			status, err := x.f.run(nil)
			if err != nil || original == nil || iterationReport(status)["iteration_complete"] != false {
				t.Fatal(status, err)
			}
			calls := value.Clone(x.f.calls)
			x.created, x.f.semanticReport = original, nil
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || !value.Equal(calls, x.f.calls) || x.creates != 1 || value.Obj(status["development_pr"])["url"] != "https://github.com/o/r/pull/9" || !strings.Contains(value.String(status["error"]), "original initial publication stopped") {
					t.Fatal("restoration erased original terminal stop", status, err, calls, x.f.calls)
				}
			}
		})
	}
}

func TestDevelopmentDraftEngineOnlyTerminalObservationSurvivesRestoration(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"closed", "merged", "deleted"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			x := newInitialFixture(t)
			x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect current implementation.", "role": "reviewer"}}, []any{})
			observed := false
			x.f.beforeDevelop = func(r *Runtime) {
				if r.PR == "" || observed {
					return
				}
				original := r.Engine.BeforeWorkspace
				r.Engine.BeforeWorkspace = func(ctx context.Context, request Request) error {
					if !observed && strings.Contains(request.ID, "/pr-iteration") {
						observed = true
						open := value.Clone(x.created).(value.Map)
						switch change {
						case "closed":
							x.created["state"] = "closed"
						case "merged":
							x.created["state"], x.created["merged"] = "closed", true
						case "deleted":
							value.Obj(x.created["head"])["repo"] = nil
						}
						err := original(ctx, request)
						x.created = open
						if err == nil {
							t.Error("engine did not observe terminal lifecycle")
						}
						return err
					}
					return original(ctx, request)
				}
			}
			status, err := x.f.run(nil)
			if err != nil || !observed || iterationReport(status)["iteration_complete"] != false {
				t.Fatal(status, err, observed)
			}
			before := value.Clone(x.f.calls)
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || !value.Equal(before, x.f.calls) || !strings.Contains(value.String(status["error"]), "original initial publication stopped") {
					t.Fatal("engine terminal observation was erased by restoration", status, err, before, x.f.calls)
				}
			}
		})
	}
}

func TestDevelopmentDraftNestedReviewUsesOriginalAlternatives(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	nested := value.Map{"skill": "dk-workflows:dk-pr-review", "options": value.Map{"tasks": []any{value.Map{"instructions": "Review the current implementation.", "role": "reviewer"}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": true, "review_skill": "dk-workflows:dk-issue-alternatives"}, "simplification": value.Map{"enabled": false}}}
	x.f.iterationOptions = developmentIterationOptions([]any{nested}, []any{})
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true || x.f.calls[x.f.id+"/pr-iteration/own_pr/0/0"] != 1 {
		t.Fatal("nested selected review lost original development authority", status, err, x.f.calls)
	}
}

func developmentIterationConsumedBudget(x *initialFixture, r *Runtime) error {
	if r.PR == "" {
		return nil
	}
	owner, err := tasks.NewImplementationStore(x.f.loc, r.Repository, "", r.Directory)
	if err != nil {
		return err
	}
	m, err := owner.Read()
	if err != nil {
		return err
	}
	state := value.Obj(value.Obj(m["runs"])[x.f.id])
	if len(value.List(state["cycles"])) != 1 {
		return errors.New("original semantic budget not retained")
	}
	state["cycles"] = []any{x.f.id, "review-2", "review-3", "review-4", "review-5"}
	if err = storage.Write(owner.Manifest(), m); err != nil {
		return err
	}
	r.Engine.Worker.(*ManagedWorker).Start.Cycle = "review-6"
	return nil
}

func TestDevelopmentDraftIterationUsesOriginalConsumedBudget(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect current code within the original allowance.", "role": "reviewer"}}, []any{})
	setup := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := setup(r); err != nil {
			return err
		}
		return developmentIterationConsumedBudget(x, r)
	}
	status, err := x.f.run(nil)
	if err != nil || x.creates != 1 || iterationReport(status)["iteration_complete"] != false || !strings.Contains(value.String(status["error"]), "review cycle budget exhausted") || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 0 {
		t.Fatal("actual selected iteration reset the original budget", status, err, x.f.calls)
	}
	if x.f.calls[x.f.id+"/implementation"] != 1 || x.f.calls[x.f.id+"/commit-preparation"] != 1 || x.created["draft"] != true {
		t.Fatal("exhaustion replaced originals or released draft", status, x.f.calls)
	}
}

func TestDevelopmentIterationOptionalReviewerRequiresCleanCurrentCoverage(t *testing.T) {
	t.Parallel()
	optional := Outcome{Optional: true, configuredReview: true, Error: "reviewer unavailable"}
	current := Outcome{Complete: true, currentReview: true, Report: value.Map{"complete": true}}
	if iterationObligationsSatisfied(aggregate("iteration", []Outcome{optional})) ||
		!iterationObligationsSatisfied(aggregate("iteration", []Outcome{optional, current})) {
		t.Fatal("optional omission did not require independent current review")
	}
	for _, field := range []string{"findings", "blockers", "concerns"} {
		optional.Report = value.Map{field: []any{"requires follow-up"}}
		if iterationObligationsSatisfied(aggregate("iteration", []Outcome{optional, current})) {
			t.Fatal("optional reviewer hid reported", field)
		}
	}
	optional.Report = value.Map{"tasks": []Outcome{{configuredReview: true, Error: "required reviewer missing"}}}
	if iterationObligationsSatisfied(aggregate("iteration", []Outcome{optional, current})) {
		t.Fatal("optional aggregate hid a required reviewer")
	}
}
