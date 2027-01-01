package workflow

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func scheduledRequest() Request {
	runner := value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{
		"execution": "sequential", "reviewers": []any{
			value.Map{"skill": "test:start", "schedule": "start"},
			value.Map{"skill": "test:end", "schedule": "end"},
			value.Map{"skill": "test:both", "schedule": "both"},
			"test:cycle",
		},
	}}
	return Request{ID: "run", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-fix", Required: true, Options: value.Map{
		"tasks": []any{value.Map{"skill": "test:before", "role": "implementation"}, runner, value.Map{"skill": "test:between", "role": "implementation"}, runner, value.Map{"skill": "test:after", "role": "implementation"}}, "finalizers": []any{value.Map{"skill": "test:final", "role": "completion-reporter"}},
		"alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false},
	}}}
}

func reviewerEngine(t *testing.T, worker Worker) Engine {
	t.Helper()
	return Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Worker: worker}
}

func TestReviewerRunPhasesAndDependencies(t *testing.T) {
	t.Parallel()
	var seen []string
	e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		seen = append(seen, r.Invocation.Skill+":"+r.ReviewerPhase)
		if r.Invocation.Skill == "test:before" && len(value.List(r.Inputs["run_start"])) == 0 {
			t.Fatal("body did not receive start results")
		}
		if r.Invocation.Skill == "test:end" && len(value.List(r.Inputs["review_context"])) != 6 {
			t.Fatal("end reviewer did not receive start and body results", r.Inputs)
		}
		return Outcome{Complete: true, Report: value.Map{"findings": []any{}}}, nil
	}))
	out, err := e.Execute(context.Background(), scheduledRequest())
	want := []string{"test:start:start", "test:both:start", "test:before:", "test:cycle:", "test:between:", "test:cycle:", "test:after:", "test:end:end", "test:both:end", "test:final:"}
	if err != nil || !out.Complete || !reflect.DeepEqual(seen, want) {
		t.Fatal(out, err, seen)
	}
}

func TestReviewerPhaseFailuresBlockLaterWork(t *testing.T) {
	t.Parallel()
	for _, fail := range []string{"test:start", "test:before", "test:end", "finding"} {
		t.Run(fail, func(t *testing.T) {
			t.Parallel()
			var seen []string
			e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
				seen = append(seen, r.Invocation.Skill)
				if r.Invocation.Skill == fail {
					return Outcome{}, errors.New("fixture failure")
				}
				findings := []any{}
				if fail == "finding" && r.Invocation.Skill == "test:end" {
					findings = append(findings, value.Map{"title": "needs verification"})
				}
				return Outcome{Complete: true, Report: value.Map{"findings": findings}}, nil
			}))
			_, err := e.Execute(context.Background(), scheduledRequest())
			if err == nil || strings.Contains(strings.Join(seen, ","), "test:final") {
				t.Fatal(err, seen)
			}
			if fail == "test:start" && len(seen) != 1 {
				t.Fatal("work continued after start failure", seen)
			}
			if fail == "test:before" && strings.Contains(strings.Join(seen, ","), "test:end") {
				t.Fatal("end ran after body failure", seen)
			}
		})
	}
}

func TestReviewerDefaultKeepsIDsAndInputs(t *testing.T) {
	t.Parallel()
	e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		if r.ID != "root/0" || r.ReviewerPhase != "" || !value.Equal(r.Inputs, value.Map{"head": "pinned", "previous": []any{}}) {
			t.Fatal("default reviewer capture changed", r)
		}
		return Outcome{Complete: true}, nil
	}))
	_, err := e.Execute(context.Background(), Request{ID: "root", Inputs: value.Map{"head": "pinned"}, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-reviewers-run", Options: value.Map{"reviewers": []any{"test:review"}}}})
	if err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneReviewerRunsBothPhases(t *testing.T) {
	t.Parallel()
	var phases []string
	e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		phases = append(phases, r.ReviewerPhase)
		return Outcome{Complete: true}, nil
	}))
	_, err := e.Execute(context.Background(), Request{ID: "root", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-reviewers-run", Options: value.Map{"reviewers": []any{value.Map{"skill": "test:review", "schedule": "both"}}}}})
	if err != nil || !reflect.DeepEqual(phases, []string{"start", "end"}) {
		t.Fatal(err, phases)
	}
}

func TestBoundaryReviewerSharedAcrossDifferentStages(t *testing.T) {
	t.Parallel()
	request := scheduledRequest()
	reviewer := value.Map{"skill": "test:shared", "schedule": "both"}
	request.Invocation.Options["tasks"] = []any{
		value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{reviewer}}},
		value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{reviewer, "test:cycle"}}},
	}
	var phases []string
	e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		if r.Invocation.Skill == "test:shared" {
			phases = append(phases, r.ReviewerPhase)
		}
		return Outcome{Complete: true}, nil
	}))
	_, err := e.Execute(context.Background(), request)
	if err != nil || !reflect.DeepEqual(phases, []string{"start", "end"}) {
		t.Fatal("shared reviewer repeated at run boundary", err, phases)
	}
}

func TestScheduledManagedReviewRequiresRunBeforeAnyWork(t *testing.T) {
	t.Parallel()
	var calls int
	worker := &ManagedWorker{Worker: workerFunc(func(context.Context, Request) (Outcome, error) {
		calls++
		return Outcome{Complete: true}, nil
	})}
	e := reviewerEngine(t, worker)
	_, err := e.Execute(context.Background(), scheduledRequest())
	if err == nil || !strings.Contains(err.Error(), "--run") || calls != 0 {
		t.Fatal(err, calls)
	}
}

func TestFailedOptionalBoundaryCannotSatisfyRequiredStage(t *testing.T) {
	t.Parallel()
	request := scheduledRequest()
	options := value.Map{"reviewers": []any{value.Map{"skill": "test:shared", "schedule": "start"}}}
	request.Invocation.Options["tasks"] = []any{
		value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "required": false, "options": options},
		value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "required": true, "options": options},
	}
	finalized := false
	calls := 0
	e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		if r.Invocation.Skill == "test:shared" {
			calls++
			if calls == 1 {
				return Outcome{}, errors.New("review failed")
			}
			return Outcome{Complete: true}, nil
		}
		finalized = true
		return Outcome{Complete: true}, nil
	}))
	_, err := e.Execute(context.Background(), request)
	if err == nil || finalized || calls != 1 {
		t.Fatal("failed optional stage bypassed required review or retried through a duplicate", err, finalized, calls)
	}
}

func TestRetainedRequiredBoundaryReviewerCannotDisappear(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	control, err := tasks.CreateWorkflow(ctx, loc, id, "")
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	var mu sync.Mutex
	engine := Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r", Lifecycle: control,
		Freshness: func(_ context.Context, req Request) (tasks.Capture, error) {
			return tasks.Capture{Fingerprint: value.MustDigest(req.Invocation), Cacheable: true}, nil
		},
		Worker: workerFunc(func(_ context.Context, req Request) (Outcome, error) {
			mu.Lock()
			calls[req.Invocation.Instructions]++
			mu.Unlock()
			return complete(req, value.Map{}), nil
		})}
	const reviewerSkill = "dk-workflows:dk-pr-reviewers-run"
	request := Request{ID: id, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-fix", Required: true,
		Options: value.Map{"alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false},
			"finalizers": []any{}, "tasks": []any{value.Map{"skill": reviewerSkill, "required": true},
				value.Map{"instructions": "dependent implementation", "role": "implementation", "required": true}}}}}
	required := value.Map{"instructions": "required scheduled reader", "schedule": "start", "required": true,
		"integrations": []config.IntegrationRequirement{integrationFixtureRequirement()}}
	replacement := value.Map{"instructions": "unadmitted replacement", "schedule": "start", "required": true}
	boundarySibling := value.Map{"instructions": "independent start review", "schedule": "start", "required": true}
	independent := value.Map{"instructions": "remaining review", "schedule": "each_cycle", "required": true}
	settings, err := engine.Config.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	write := func(list ...any) {
		t.Helper()
		if err := storage.Write(settings, value.Map{"schema_version": 1,
			"skill_defaults": value.Map{reviewerSkill: value.Map{"options": value.Map{"reviewers": list, "execution": "parallel"}}}}); err != nil {
			t.Fatal(err)
		}
	}
	write(required, boundarySibling, independent)
	out, err := engine.Execute(ctx, request)
	if err == nil || out.Complete || !strings.Contains(err.Error(), "integration preflight unavailable") {
		t.Fatal(out, err)
	}
	originalID := id + "/reviewer-stages/0/start/0"
	siblingID := id + "/reviewer-stages/0/start/1"
	for _, list := range [][]any{{boundarySibling, independent}, {replacement, boundarySibling, independent}, {boundarySibling, independent}} {
		engine.Lifecycle, err = tasks.OpenWorkflow(loc, id, "")
		if err != nil {
			t.Fatal(err)
		}
		write(list...)
		if err = engine.Lifecycle.Resume(ctx); err != nil {
			t.Fatal(err)
		}
		out, err = engine.Execute(ctx, request)
		if err == nil || out.Complete || !strings.Contains(err.Error(), "retained required reviewer") {
			t.Fatal("plan drift released a never-admitted required reviewer", out, err)
		}
		seen, reused := false, false
		for _, child := range lifecycleTasks(t, out) {
			seen = seen || child.ID == originalID && !child.Optional && child.State == "blocked"
			children, _ := child.Report["tasks"].([]Outcome)
			for _, sibling := range children {
				reused = reused || sibling.ID == siblingID && sibling.Complete && sibling.Reused
			}
		}
		if !seen || !reused || calls["independent start review"] != 1 || calls["remaining review"] != 1 || calls["unadmitted replacement"] != 0 || calls["dependent implementation"] != 0 {
			t.Fatal("selection drift hid the original slot or disturbed its independent sibling", out, calls)
		}
	}
}

func TestStandaloneReviewerFailureWithSelectionDriftStopsLaterPhases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var calls []string
	e := reviewerEngine(t, workerFunc(func(_ context.Context, request Request) (Outcome, error) {
		calls = append(calls, request.Invocation.Skill)
		return Outcome{}, errors.New("review failed")
	}))
	request := Request{ID: tasks.ID(), Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-reviewers-run", Options: value.Map{
		"execution": "parallel", "reviewers": []any{value.Map{"skill": "test:missing", "schedule": "start"}, value.Map{"skill": "test:failure", "schedule": "start"}, "test:later"},
	}}}
	var err error
	e.Lifecycle, err = tasks.CreateWorkflow(ctx, e.Config.Locations, request.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = e.Lifecycle.Admit(ctx, "fixture"); err != nil {
		t.Fatal(err)
	}
	e.Freshness = func(context.Context, Request) (tasks.Capture, error) {
		return tasks.Capture{Fingerprint: "fixed", Cacheable: true}, nil
	}
	groups, _, err := e.Config.Plan(request.Invocation.Skill, "reviewers", "", "", request.Invocation.Options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.pinStandaloneReviewers(ctx, request, groups); err != nil {
		t.Fatal(err)
	}
	request.Invocation.Options["reviewers"] = value.List(request.Invocation.Options["reviewers"])[1:]
	_, err = e.reviewers(ctx, request, nil)
	if !errors.Is(err, errRetainedReviewerSelection) || !strings.Contains(err.Error(), "review failed") || !reflect.DeepEqual(calls, []string{"test:failure"}) {
		t.Fatal(calls, err)
	}
}

func TestOptionalPlanReviewerPreflightUsesRetainedSlots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLifecycleFixture(t)
	e := reviewerEngine(t, workerFunc(func(context.Context, Request) (Outcome, error) {
		return Outcome{}, errors.New("unexpected work during preflight")
	}))
	e.Lifecycle = f.control
	const skill = "dk-workflows:dk-pr-reviewers-run"
	reviewers := []any{value.Map{"skill": "test:missing", "required": true}, value.Map{"skill": "test:remaining", "required": true}}
	options := value.Map{"reviewers": reviewers, "execution": "sequential"}
	groups, _, err := e.Config.Plan(skill, "reviewers", "", "", options)
	if err != nil {
		t.Fatal(err)
	}
	stage := Request{ID: f.id + "/0", reviewerPlanOwned: true, Invocation: config.Invocation{Skill: skill, Required: false}}
	if _, _, _, err = e.selectRetainedReviewers(ctx, stage, "each_cycle", groups); err != nil {
		t.Fatal(err)
	}
	options["reviewers"] = reviewers[1:]
	request := lifecyclePlan(f.id)
	request.Invocation.Options["tasks"] = []any{value.Map{"skill": skill, "required": false, "options": options}}
	request.Inputs = value.Map{"task_bindings": value.Map{stage.ID + "/1": value.Map{"inputs": []any{"head"}}}}
	if err := e.Preflight(request); err != nil {
		t.Fatal("preflight lost the remaining reviewer's original slot", err)
	}
}

func TestReviewerParallelLimitAndOptionalFailure(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var mu sync.Mutex
	active, peak, finished := 0, 0, 0
	ready := make(chan struct{})
	e := reviewerEngine(t, workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
		mu.Lock()
		active++
		if active > peak {
			peak = active
			if peak == 2 {
				close(ready)
			}
		}
		mu.Unlock()
		defer func() { mu.Lock(); active--; finished++; mu.Unlock() }()
		select {
		case <-ready:
		case <-ctx.Done():
			return Outcome{}, ctx.Err()
		}
		if r.Invocation.Skill == "test:optional" {
			return Outcome{ID: r.ID}, errors.New("reviewer unavailable")
		}
		return complete(r, value.Map{"findings": []any{}}), nil
	}))
	e.Concurrency = 4
	req := Request{ID: "review", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-reviewers-run", Options: value.Map{"execution": "parallel", "max_parallel": 2, "reviewers": []any{"test:first", value.Map{"skill": "test:optional", "required": false}, "test:third", "test:fourth"}}}}
	out, err := e.Execute(ctx, req)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || !out.Complete || active != 0 || peak != 2 || finished != 4 || e.Concurrency != 4 || !partialIncomingCoverage(out) {
		t.Fatal(err, active, peak, finished, out)
	}
	children := out.Report["tasks"].([]Outcome)
	if len(children) != 4 || !children[1].Optional || children[1].Error == "" || !outcomeSatisfied(children[0]) || !outcomeSatisfied(children[2]) || !outcomeSatisfied(children[3]) {
		t.Fatal(children)
	}
}
