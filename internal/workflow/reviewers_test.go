package workflow

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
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
