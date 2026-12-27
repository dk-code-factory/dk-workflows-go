package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestDevelopmentReadinessRetainsSelectedLocalSuiteBeforePush(t *testing.T) {
	t.Parallel()
	testSelectedLocalSuiteBeforePush(t, false)
}

func TestFixCyclesResumeFailedLocalCandidateBeforePush(t *testing.T) {
	t.Parallel()
	testSelectedLocalSuiteBeforePush(t, true)
}

func testSelectedLocalSuiteBeforePush(t *testing.T, interrupt bool) {
	x := smallFixFixture(t, "local")
	if interrupt {
		x.f.beforeDevelop = func(r *Runtime) {
			before := r.Engine.BeforeWorkspace
			r.Engine.BeforeWorkspace = func(ctx context.Context, req Request) error {
				if strings.Contains(req.ID, "/fix-repair/") && strings.Contains(req.ID, "/cycle-validation/") {
					return fmt.Errorf("interrupted before local validation")
				}
				return before(ctx, req)
			}
		}
	}
	draft := enableDraftFixture(x)
	x.ci = nil
	const base = "package first\nfunc answer() int { return 2 }\nfunc other() int { return 1 }\n"
	const bad = "package first\nfunc answer() int { return 2 }\nfunc other() int { return 3 }\n"
	const badRepair = "package first\nfunc answer() int { return 2 }\nfunc other() int { return 5 }\n"
	const corrected = "package first\nfunc answer() int { return 2 }\nfunc other() int { return 4 }\n"
	x.f.implementationEffects[0].Content = base
	x.f.implementationEffects[1].Content += "\nfunc TestAdditional(t *testing.T) { if other() == 3 || other() == 5 { t.Fatal(\"unexpected additional result\") } }\n"
	x.f.inputs["operation"] = "go-suite"
	x.f.iterationOptions = developmentIterationOptions([]any{
		value.Map{"instructions": "Apply the selected edit.", "role": "implementation"},
		value.Map{"skill": config.ValidationSkill, "required": true},
		value.Map{"instructions": "Review the current implementation and regression tests.", "role": "reviewer"},
	}, []any{})
	x.f.iterationEffects[0].Content, x.f.iterationEffects[0].Expected = bad, value.Hash([]byte(base))
	failedSuites, repairs := 0, 0
	x.f.nativeCall = func(ctx context.Context, id string, _ agents.Request) error {
		switch {
		case strings.Contains(id, "/finding-verification/"):
			for _, finding := range value.List(value.Obj(x.f.observed[id]["inputs"])["findings"]) {
				failed := value.Obj(value.Obj(finding)["finding"])
				if failed["kind"] == "validation_failure" && strings.Contains(fmt.Sprint(failed["operation"]), "./...") {
					failedSuites++
				}
			}
		case strings.Contains(id, "/fix-repair/") && strings.HasSuffix(id, "/implementation"):
			remote, err := tasks.Git(ctx, x.remote, "show", "refs/heads/dk-workflows/"+x.f.id+":first.go")
			if err != nil || string(remote) != base {
				return fmt.Errorf("failed suite candidate unexpectedly entered the remote history: %q, %v", remote, err)
			}
			repairs++
			if repairs == 1 {
				x.f.iterationEffects[0].Content, x.f.iterationEffects[0].Expected = badRepair, value.Hash([]byte(bad))
			} else {
				x.f.iterationEffects[0].Content, x.f.iterationEffects[0].Expected = corrected, value.Hash([]byte(badRepair))
			}
		}
		return nil
	}
	status, err := x.f.run(nil)
	if interrupt {
		if err != nil || !strings.Contains(value.String(status["error"]), "interrupted before local validation") {
			t.Fatal("missed interruption", status["error"], err)
		}
		x.f.beforeDevelop = nil
		status, err = x.f.run(&tasks.Continuation{})
	}
	head, headErr := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
	raw, showErr := tasks.Git(context.Background(), x.remote, "show", head+":first.go")
	if err != nil || headErr != nil || showErr != nil || failedSuites != 2 || repairs != 2 || string(raw) != corrected || draft.ready != 1 {
		t.Fatalf("selected local suite failure did not gate publication and repair: branch=%q, verified suite failures=%d, repairs=%d, ready=%d, error=%v, head=%v, show=%v, result=%v", raw, failedSuites, repairs, draft.ready, err, headErr, showErr, status["error"])
	}
	parent, err := tasks.Git(context.Background(), x.remote, "show", head+"^:first.go")
	if err != nil || string(parent) != base {
		t.Fatalf("failed suite candidate became a published ancestor: %q, %v", parent, err)
	}
}

func TestDevelopmentReadinessRetainsObservedCheckBeforeFirstMark(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.observationTimeout = 2 * time.Minute
	draft := enableDraftFixture(x)
	x.f.iterationOptions = developmentIterationOptions(
		[]any{value.Map{"instructions": "Review the exact implementation.", "role": "reviewer"}},
		[]any{value.Map{"skill": "dk-workflows:dk-ci", "options": value.Map{"timeout_seconds": 30, "poll_interval_seconds": 1}}},
	)
	const name = "license-report"
	removed, removeAfterFinalizer := false, true
	x.ci = func(head string) ([]any, []any, []any) {
		check := func(id int, name string) value.Map {
			return value.Map{"id": id, "head_sha": head, "name": name, "status": "completed", "conclusion": "success", "app": value.Map{"slug": "fixture", "id": 7}}
		}
		checks := []any{check(1, "tests")}
		if !removed {
			checks = append(checks, check(2, name))
		}
		return checks, []any{}, []any{}
	}
	observed := false
	x.f.beforeDevelop = func(r *Runtime) {
		finalize := r.Engine.Finalize
		r.Engine.Finalize = func(ctx context.Context, request Request) (Outcome, error) {
			out, err := finalize(ctx, request)
			if request.Invocation.Skill == "dk-workflows:dk-ci" && err == nil && out.Complete {
				for _, raw := range value.List(value.Obj(out.Report["ci"])["checks"]) {
					observed = observed || value.Obj(raw)["name"] == name
				}
				removed = removeAfterFinalizer
			}
			return out, err
		}
	}
	status, err := x.f.run(nil)
	if err != nil || !observed || !removed || draft.ready != 0 || x.created["draft"] != true {
		t.Fatalf("missing selected check did not gate mark-ready: observed=%t, removed=%t, ready=%d, draft=%v, error=%v, result=%v", observed, removed, draft.ready, x.created["draft"], err, status["error"])
	}
	removed, removeAfterFinalizer = false, false
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || draft.ready != 1 || x.created["draft"] != false || x.f.lastDevelop.Report["ready"] != true {
		t.Fatalf("restored exact-head obligations did not permit readiness: ready=%d, draft=%v, error=%v, result=%v", draft.ready, x.created["draft"], err, status["error"])
	}
}
