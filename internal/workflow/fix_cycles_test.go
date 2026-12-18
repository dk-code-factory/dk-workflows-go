package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const brokenAnswer = "package first\nfunc answer() int { return 1 }\n"
const fixedAnswer = "package first\nfunc answer() int { return 2 }\n"

func smallFixFixture(t *testing.T, mode string) *initialFixture {
	t.Helper()
	x := newCIRepairFixture(t, "code")
	x.f.observationTimeout = 120 * time.Second
	x.f.implementationEffects = []fileEffect{
		{Kind: "add", Path: "first.go", Content: brokenAnswer, Mode: 0644},
		{Kind: "add", Path: "first_test.go", Content: "package first\nimport \"testing\"\nfunc TestRegression(t *testing.T) { if answer() != 2 { t.Fatal(\"wrong result\") } }\n", Mode: 0644},
		{Kind: "add", Path: "go.mod", Content: "module example.test/first\n\ngo 1.22\n", Mode: 0644},
	}
	x.f.iterationEffects = []fileEffect{{Kind: "modify", Path: "first.go", Content: fixedAnswer, Mode: 0644, Expected: value.Hash([]byte(brokenAnswer)), ExpectedMode: 0644}}
	test := config.GoTestSelection{Path: "first_test.go", Name: "TestRegression"}
	x.f.validation = &config.ValidationOptions{BroadLocation: mode, TargetedTests: []config.GoTestSelection{test}}
	x.f.inputs = value.Map{"operation": GoTestOperationID(test)}
	x.f.minimalInputs = true
	setup := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := setup(r); err != nil {
			return err
		}
		r.Validation = &ValidationBroker{Config: r.Engine.Config, Repository: r.Repository, Directory: r.Directory, GoTests: true}
		return nil
	}
	review := value.Map{"instructions": "Review the current implementation and regression test.", "role": "reviewer"}
	selected, finals := []any{review}, []any{value.Map{"skill": "dk-workflows:dk-ci", "options": value.Map{"timeout_seconds": 30, "poll_interval_seconds": 1}}}
	if mode == "local" {
		selected = []any{value.Map{"skill": config.ValidationSkill}, review}
		finals = []any{}
	}
	x.f.iterationOptions = developmentIterationOptions(selected, finals)
	x.ci = func(head string) ([]any, []any, []any) {
		checks, runs, jobs := fixtureRound(head, 1, false)
		data, _ := tasks.Git(context.Background(), x.remote, "show", head+":first.go")
		if string(data) == fixedAnswer {
			value.Obj(checks[0])["conclusion"] = "success"
			value.Obj(jobs[0])["conclusion"] = "success"
			value.Obj(runs[0])["conclusion"] = "success"
		}
		return checks, runs, jobs
	}
	previous := x.f.semanticReport
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		if previous != nil {
			report = previous(id, report)
		}
		if strings.Contains(id, "/finding-verification/") {
			rows := []any{}
			for _, raw := range value.List(value.Obj(x.f.observed[id]["inputs"])["findings"]) {
				rows = append(rows, value.Map{"id": value.Obj(raw)["id"], "status": "confirmed", "reason": "TestRegression expects answer two; source returns one.", "references": []any{"first.go", "first_test.go"}})
			}
			report["dispositions"] = rows
		}
		return report
	}
	return x
}

func TestFixCyclesSmallBugLocalAndCI(t *testing.T) {
	for _, mode := range []string{"local", "ci"} {
		t.Run(mode, func(t *testing.T) {
			x := smallFixFixture(t, mode)
			status, err := x.f.run(nil)
			if err != nil || iterationReport(status)["iteration_complete"] != true {
				t.Fatal("failed validation did not repair and refresh review", status, err, x.f.calls)
			}
			data, err := os.ReadFile(filepath.Join(x.f.last.Directory, "first.go"))
			if err != nil || string(data) != fixedAnswer || x.creates != 1 || x.created["draft"] != true {
				t.Fatal("actual managed repair or original draft identity lost", string(data), err)
			}
			reviewID := x.f.id + "/pr-iteration/own_pr/0"
			if mode == "local" {
				reviewID = x.f.id + "/pr-iteration/own_pr/1"
			}
			wantReviews := 2
			if mode == "local" {
				wantReviews = 1 // Failed predecessor prevents the initial review.
			}
			if x.f.calls[reviewID] != wantReviews {
				t.Fatal("required affected review did not run on repaired source", reviewID, x.f.calls)
			}
			owner, err := tasks.NewImplementationStore(x.f.loc, x.f.last.Repository, "", x.f.last.Directory)
			if err != nil {
				t.Fatal(err)
			}
			before, err := owner.Read()
			if err != nil {
				t.Fatal(err)
			}
			// Unchanged restart may reuse review; validation without an external
			// environment reuse assertion remains restrictive in local mode.
			calls := value.Clone(x.f.calls)
			status, err = x.f.run(&tasks.Continuation{})
			if err != nil || !value.Equal(calls, x.f.calls) || x.creates != 1 {
				t.Fatal("restart repeated paid siblings or publication", status, err, calls, x.f.calls)
			}
			after, err := owner.Read()
			if err != nil || !value.Equal(before["runs"], after["runs"]) {
				t.Fatal("restart reset or recharged consumed task allowances", err, before["runs"], after["runs"])
			}
		})
	}
}

func TestFixCyclesMissingCurrentReviewAndConcernsBlock(t *testing.T) {
	for _, kind := range []string{"missing", "historical", "concerns", "unverified"} {
		t.Run(kind, func(t *testing.T) {
			x := newInitialFixture(t)
			review := value.Map{"instructions": "Review current code.", "role": "reviewer"}
			selected := []any{review}
			if kind == "missing" {
				selected = []any{}
			}
			if kind == "historical" {
				selected = []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{value.Map{"instructions": "Review historical code.", "schedule": "both"}}}}}
			}
			x.f.iterationOptions = developmentIterationOptions(selected, []any{})
			x.f.semanticReport = func(id string, report value.Map) value.Map {
				if strings.Contains(id, "/pr-iteration/") {
					if kind == "concerns" {
						report["concerns"] = []any{"unresolved source concern"}
					}
					if kind == "unverified" {
						report["findings"] = []any{value.Map{"description": "possible bug"}}
					}
				}
				return report
			}
			status, err := x.f.run(nil)
			if err != nil || iterationReport(status)["iteration_complete"] == true || x.created["draft"] != true {
				t.Fatal("incomplete review obligation established completion", status, err)
			}
			if _, err := os.Stat(filepath.Join(x.f.last.Directory, "repair.go")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unverified review dispatched source edits", err)
			}
		})
	}
}

func TestFixCyclePublicationUsesCurrentReviewedHead(t *testing.T) {
	x := smallFixFixture(t, "ci")
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal(status, err)
	}
	head, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
	if err != nil {
		t.Fatal(err)
	}
	review := x.f.observed[x.f.id+"/pr-iteration/own_pr/0"]
	if value.Obj(review["inputs"])["head"] != head {
		t.Fatal("historical source was accepted as current code review", review, head)
	}
}

func findingFixFixture(t *testing.T) *initialFixture {
	t.Helper()
	x := smallFixFixture(t, "ci")
	x.ci = nil // Review findings, rather than CI, identify this same code bug.
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{
		value.Map{"instructions": "Review historical boundary.", "schedule": "both"},
		value.Map{"instructions": "Review current code."},
	}}}}, []any{})
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		data, _ := os.ReadFile(filepath.Join(x.f.last.Directory, "first.go"))
		broken := string(data) == brokenAnswer
		if strings.Contains(id, "/finding-verification/") {
			rows := []any{}
			status := "resolved"
			if broken {
				status = "confirmed"
			}
			for _, raw := range value.List(value.Obj(x.f.observed[id]["inputs"])["findings"]) {
				rows = append(rows, value.Map{"id": value.Obj(raw)["id"], "status": status, "reason": "Checked answer and its exact regression expectation.", "references": []any{"first.go", "first_test.go"}})
			}
			report["dispositions"] = rows
		} else if broken && strings.Contains(id, "/pr-iteration/") && !strings.HasSuffix(id, "/implementation") && !strings.HasSuffix(id, "/commit-preparation") {
			report["findings"] = []any{value.Map{"path": "first.go", "description": "answer returns one but regression requires two"}}
		}
		return report
	}
	return x
}

func TestFixCyclesHistoricalFindingsRepairAndResume(t *testing.T) {
	x := findingFixFixture(t)
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal("historical finding did not reach verified disposition and current review", status, err, x.f.calls)
	}
	for id, calls := range x.f.calls {
		if strings.Contains(id, "/reviewer-stages/") && calls != 1 {
			t.Fatal("historical boundary reviewer repeated after source repair", id, calls)
		}
	}
	calls := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(calls, x.f.calls) {
		t.Fatal("restart repeated historical review, repair or valid current sibling", status, err, calls, x.f.calls)
	}
	verified := 0
	for _, operation := range repairOperations(t, x) {
		if value.Obj(operation["request"])["kind"] == "fix-repair-push" && operation["status"] == "verified" {
			verified++
		}
	}
	if verified != 1 || x.creates != 1 {
		t.Fatal("finding repair lost original publication identity", verified, x.creates)
	}
}

func TestFixCyclesInterruptedRepairKeepsIdentity(t *testing.T) {
	x := findingFixFixture(t)
	interrupted := false
	x.f.beforeDevelop = func(r *Runtime) {
		r.commitPlanningFault = func(phase string, _ gitstate.CommitPlan) error {
			if r.PR != "" && !interrupted {
				interrupted = true
				return errors.New("interrupt after original managed finding repair")
			}
			return nil
		}
	}
	status, err := x.f.run(nil)
	if err != nil || !interrupted || iterationReport(status)["iteration_complete"] == true {
		t.Fatal("actual finding repair interruption was not exercised", status, err)
	}
	repairs := map[string]int{}
	for id, calls := range x.f.calls {
		if strings.Contains(id, "/fix-repair/") && strings.HasSuffix(id, "/implementation") {
			repairs[id] = calls
		}
	}
	if len(repairs) != 1 {
		t.Fatal("interruption did not follow a managed repair", repairs, x.f.calls)
	}
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal("original interrupted repair did not resume", status, err, x.f.calls)
	}
	for id, calls := range repairs {
		if calls != 1 || x.f.calls[id] != calls {
			t.Fatal("repair was repeated under a new or original task identity", id, repairs, x.f.calls)
		}
	}
}

func TestFixCyclesExhaustOriginalReviewBudget(t *testing.T) {
	x := smallFixFixture(t, "ci")
	x.f.beforeDevelop = func(r *Runtime) {
		if managed, ok := r.Engine.Worker.(*ManagedWorker); ok {
			managed.Start.Limits = value.Map{"review_cycles": 1}
		}
	}
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] == true || !strings.Contains(value.String(status["error"]), "review cycle budget exhausted") {
		t.Fatal("current review refreshed without charging the original budget", status, err, x.f.calls)
	}
	owner, err := tasks.NewImplementationStore(x.f.loc, x.f.last.Repository, "", x.f.last.Directory)
	if err != nil {
		t.Fatal(err)
	}
	before, err := owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	budget, err := tasks.ReviewBudget(value.Obj(value.Obj(before["runs"])[x.f.id]))
	if err != nil || budget["used"] != 1 || budget["remaining"] != 0 {
		t.Fatal("actual original cycle reservation was not exhausted", budget, err)
	}
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	after, readErr := owner.Read()
	if err != nil || readErr != nil || iterationReport(status)["iteration_complete"] == true || !value.Equal(before["runs"], after["runs"]) {
		t.Fatal("reopen reset consumed cycle/retry allowances", status, err, readErr, before["runs"], after["runs"])
	}
}

func TestFixCyclesRelevantRefreshRetainsScopedSibling(t *testing.T) {
	x := smallFixFixture(t, "ci")
	x.f.iterationOptions = developmentIterationOptions([]any{[]any{
		value.Map{"instructions": "Review changed source.", "role": "reviewer"},
		value.Map{"instructions": "Review unchanged module identity.", "role": "reviewer"},
	}}, []any{value.Map{"skill": "dk-workflows:dk-ci", "options": value.Map{"timeout_seconds": 30, "poll_interval_seconds": 1}}})
	x.f.beforeDevelop = func(r *Runtime) {
		fix := r.Engine.FixPlan
		r.Engine.FixPlan = func(ctx context.Context, request Request, round func(context.Context, Request) (Outcome, error)) (Outcome, error) {
			// Supply the ordinary explicit binding before child admission and
			// capture; late preparation changes would be rejected as stale.
			request.Inputs = value.Merge(request.Inputs, value.Map{"task_bindings": value.Map{request.ID + "/1": value.Map{"paths": []any{"go.mod"}, "inputs": []any{}}}})
			return fix(ctx, request, round)
		}
		r.Engine.Dependencies = func(request Request, prior []Outcome) ([]Outcome, error) {
			if request.Invocation.Instructions == "Review unchanged module identity." {
				return nil, nil
			}
			return prior, nil
		}
	}
	status, err := x.f.run(nil)
	root := x.f.id + "/pr-iteration/own_pr/"
	if err != nil || iterationReport(status)["iteration_complete"] != true || x.f.calls[root+"0"] != 2 || x.f.calls[root+"1"] != 1 {
		t.Fatal("repair refreshed a valid scoped sibling or reused stale affected review", status, err, x.f.calls)
	}
	calls := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(calls, x.f.calls) {
		t.Fatal("restart repeated valid selected originals", status, err, calls, x.f.calls)
	}
}
