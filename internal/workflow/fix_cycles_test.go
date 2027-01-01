package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

const brokenAnswer = "package first\nfunc answer() int { return 1 }\n"
const fixedAnswer = "package first\nfunc answer() int { return 2 }\n"

func TestFixCyclesPublishesBeforeNextSelectedSourceOwner(t *testing.T) {
	t.Parallel()
	x := smallFixFixture(t, "ci")
	x.ci = nil
	x.f.iterationOptions = developmentIterationOptions([]any{
		value.Map{"instructions": "Apply the first selected change.", "role": "implementation"},
		value.Map{"instructions": "Apply the next selected change.", "role": "implementation"},
		value.Map{"instructions": "Review both selected changes.", "role": "reviewer"},
	}, []any{})
	secondHead := ""
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		if id == x.f.id+"/pr-iteration/own_pr/0" {
			x.f.iterationEffects = []fileEffect{{Kind: "add", Path: "second.go", Content: "package first\n", Mode: 0644}}
		}
		if id == x.f.id+"/pr-iteration/own_pr/1" {
			secondHead = value.String(value.Obj(x.f.observed[id]["inputs"])["head"])
		}
		return report
	}
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true || secondHead == "" || secondHead == value.Obj(x.created["head"])["sha"] {
		t.Fatal("next source owner did not progress through intermediate publication", status, err, secondHead)
	}
	body, err := tasks.Git(context.Background(), x.remote, "show", secondHead+":first.go")
	if err != nil || string(body) != fixedAnswer {
		t.Fatal("second native assignment did not consume the first published edit", string(body), err, secondHead)
	}
	body, err = os.ReadFile(filepath.Join(x.f.last.Directory, "second.go"))
	if err != nil || string(body) != "package first\n" || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 1 || x.f.calls[x.f.id+"/pr-iteration/own_pr/1"] != 1 {
		t.Fatal("source actions were repeated or the next edit was not applied", string(body), err, x.f.calls)
	}
	owner := x.implementationStore(t)
	before, err := owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	calls := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	after, readErr := owner.Read()
	if err != nil || readErr != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(calls, x.f.calls) || !value.Equal(before["runs"], after["runs"]) {
		t.Fatal("source-owner restart replayed work or reset original allowances", status, err, readErr, calls, x.f.calls)
	}
}

func TestFixCyclesFindingAfterSelectedEditReachesRepair(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"local", "ci", "ci-interrupted", "ci-stopped"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			testFixCyclesFindingAfterSelectedEdit(t, mode)
		})
	}
}

func testFixCyclesFindingAfterSelectedEdit(t *testing.T, mode string) {
	t.Helper()
	phaseToStop := "after-fix-repair-preparation"
	if mode == "ci-stopped" {
		phaseToStop = "before-ci-repair-push"
	}
	interrupt := mode == "ci-interrupted" || mode == "ci-stopped"
	if interrupt {
		mode = "ci"
	}
	x := smallFixFixture(t, mode)
	x.ci = nil
	setup := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := setup(r); err != nil {
			return err
		}
		r.Validation.ReuseContract = "isolated pure regression without external test inputs"
		return nil
	}
	wrongEdit := "package first\nfunc answer() int { return 3 }\n"
	x.f.iterationEffects = []fileEffect{{Kind: "modify", Path: "first.go", Content: wrongEdit, Mode: 0644, Expected: value.Hash([]byte(brokenAnswer)), ExpectedMode: 0644}}
	x.f.iterationOptions = developmentIterationOptions([]any{
		value.Map{"instructions": "Implement the selected change.", "role": "implementation"},
		value.Map{"instructions": "Review the selected edit.", "role": "reviewer"},
	}, []any{})
	interrupted := false
	if interrupt {
		x.f.beforeDevelop = func(r *Runtime) {
			r.integrationFault = func(phase string) error {
				if phase == phaseToStop && !interrupted {
					interrupted = true
					return errors.New("interrupt selected implementation's durable publication")
				}
				return nil
			}
		}
	}
	reviewHeads := []string{}
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		if id == x.f.id+"/pr-iteration/own_pr/0" {
			x.f.iterationEffects = []fileEffect{{Kind: "modify", Path: "first.go", Content: fixedAnswer, Mode: 0644, Expected: value.Hash([]byte(wrongEdit)), ExpectedMode: 0644}}
		}
		data, _ := os.ReadFile(filepath.Join(x.f.last.Directory, "first.go"))
		if strings.Contains(id, "/finding-verification/") {
			rows := []any{}
			for _, raw := range value.List(value.Obj(x.f.observed[id]["inputs"])["findings"]) {
				rows = append(rows, value.Map{"id": value.Obj(raw)["id"], "status": "confirmed", "reason": "The selected edit returns three while the regression requires two.", "references": []any{"first.go", "first_test.go"}})
			}
			report["dispositions"] = rows
		} else if id == x.f.id+"/pr-iteration/own_pr/1" {
			reviewHeads = append(reviewHeads, value.String(value.Obj(x.f.observed[id]["inputs"])["head"]))
			if string(data) == wrongEdit {
				report["findings"] = []any{value.Map{"path": "first.go", "description": "The selected edit returns three instead of two"}}
			}
		}
		return report
	}
	status, err := x.f.run(nil)
	if interrupt {
		if err != nil || !interrupted || iterationReport(status)["iteration_complete"] == true {
			t.Fatal("selected publication interruption was not exercised", status, err, interrupted)
		}
		status, err = x.f.run(&tasks.Continuation{})
	}
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal("finding after actual selected edit did not reach focused repair", status, err, x.f.calls)
	}
	head, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
	if err != nil {
		t.Fatal(err)
	}
	body, err := tasks.Git(context.Background(), x.remote, "show", head+":first.go")
	wantReviews := 2
	if mode == "ci" {
		wantReviews++ // The intermediate published edit requires new-head review.
	}
	if err != nil || string(body) != fixedAnswer || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 1 || x.f.calls[x.f.id+"/pr-iteration/own_pr/1"] != wantReviews {
		t.Fatal("repair was not published and reviewed again", string(body), err, x.f.calls)
	}
	seen := map[string]bool{}
	for _, reviewed := range reviewHeads {
		if reviewed == "" || seen[reviewed] {
			t.Fatal("review repeated an old head instead of consuming distinct publications", reviewHeads)
		}
		seen[reviewed] = true
	}
	if len(reviewHeads) != wantReviews || reviewHeads[len(reviewHeads)-1] != head {
		t.Fatal("final review did not consume the repaired published head", reviewHeads, head)
	}
	repairs := 0
	for id, calls := range x.f.calls {
		if strings.Contains(id, "/fix-repair/") && strings.HasSuffix(id, "/implementation") {
			repairs += calls
		}
	}
	if repairs != 1 {
		t.Fatal("the confirmed post-edit finding did not dispatch one focused repair", x.f.calls)
	}
	calls := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(calls, x.f.calls) {
		t.Fatal("restart repeated the fulfilled selected writer or current review", status, err, calls, x.f.calls)
	}
}

func TestFixCyclesDismissedFindingRetainsRequiredFailure(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"sibling", "validation"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			x := smallFixFixture(t, "local")
			if kind == "sibling" {
				x.f.iterationOptions = developmentIterationOptions([]any{
					value.Map{"instructions": "Review current code.", "role": "reviewer"},
					value.Map{"instructions": "Perform another required analysis.", "role": "reviewer"},
				}, []any{})
				x.f.semanticResult = func(id string, report value.Map) (value.Map, error) {
					if id == x.f.id+"/pr-iteration/own_pr/1" {
						return nil, errors.New("independent required sibling failure")
					}
					return report, nil
				}
			}
			x.f.semanticReport = func(id string, report value.Map) value.Map {
				if strings.Contains(id, "/finding-verification/") {
					rows := []any{}
					for _, raw := range value.List(value.Obj(x.f.observed[id]["inputs"])["findings"]) {
						rows = append(rows, value.Map{"id": value.Obj(raw)["id"], "status": "false_positive", "reason": "The reported code defect is not established; the required task failure remains unresolved.", "references": []any{"first.go", "first_test.go"}})
					}
					report["dispositions"] = rows
				} else if kind == "sibling" && id == x.f.id+"/pr-iteration/own_pr/0" {
					report["findings"] = []any{value.Map{"description": "Dismissed source finding"}}
				}
				return report
			}
			rounds, diagnostics := 0, 0
			x.f.beforeDevelop = func(r *Runtime) {
				fix := r.Engine.FixPlan
				r.Engine.FixPlan = func(ctx context.Context, request Request, round func(context.Context, Request) (Outcome, error)) (Outcome, error) {
					return fix(ctx, request, func(ctx context.Context, request Request) (Outcome, error) {
						rounds++
						if rounds > 1 {
							return Outcome{ID: request.ID}, errors.New("fixture rejected an extra unchanged round")
						}
						out, err := round(ctx, request)
						diagnostics = len(fixFindings(out))
						return out, err
					})
				}
			}
			status, err := x.f.run(nil)
			if err != nil || rounds != 1 || diagnostics != 1 || iterationReport(status)["iteration_complete"] == true || !strings.Contains(value.String(status["error"]), "required task remains incomplete after finding verification") {
				t.Fatal("dismissal retried or hid a required failure", status, err, rounds, diagnostics)
			}
			verifications := 0
			for id, calls := range x.f.calls {
				if strings.Contains(id, "/finding-verification/") {
					verifications += calls
				}
				if strings.Contains(id, "/fix-repair/") {
					t.Fatal("dismissed finding dispatched repair", id)
				}
			}
			if verifications != 1 {
				t.Fatal("failure was not independently verified exactly once", x.f.calls)
			}
		})
	}
}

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

func TestDevelopmentAcceptanceSmallBugLocalAndCI(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"local", "ci"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			x := smallFixFixture(t, mode)
			seedAcceptanceBug(t, x)
			draft := enableDraftFixture(x)
			draft.lostReady = true
			const pr = "https://github.com/o/r/pull/9"
			ctx := context.Background()
			firstHead := ""
			x.mutate = func(created value.Map) error {
				head := value.String(value.Obj(created["head"])["sha"])
				first, err := tasks.Git(ctx, x.remote, "show", head+":first.go")
				if err != nil || string(first) != brokenAnswer || created["draft"] != true || x.creates != 1 {
					return fmt.Errorf("first code was not published as a draft: %q, %v", first, err)
				}
				for assignment, count := range x.f.calls {
					if count > 0 && strings.Contains(assignment, "/pr-iteration/") {
						return errors.New("iteration started before first-code draft")
					}
				}
				firstHead = head
				return nil
			}
			var testedTarget bool
			x.f.nativeCall = func(ctx context.Context, id string, native agents.Request) error {
				if id == x.f.id+"/implementation" && x.f.calls[x.f.id+"/issue-alternatives/assessment"] != 1 {
					return errors.New("managed implementation started before issue alternatives")
				}
				if mode != "ci" || !strings.Contains(id, "/ci-repair/") || !strings.HasSuffix(id, "/implementation") {
					return nil
				}
				var run agents.Tool
				for _, tool := range native.Agent.Tools {
					if tool.Name == "run_validation" {
						run = tool
						break
					}
				}
				if run.Execute == nil {
					return errors.New("focused repair lacks the validation broker")
				}
				if _, err := run.Execute(ctx, json.RawMessage(`{"operation":"go-suite"}`)); err == nil || !strings.Contains(err.Error(), "prohibits broad local validation") {
					return fmt.Errorf("CI worker did not refuse local suite: %v", err)
				}
				test := config.GoTestSelection{Path: "first_test.go", Name: "TestRegression"}
				raw, err := json.Marshal(value.Map{"operation": GoTestOperationID(test)})
				if err != nil {
					return err
				}
				result, err := run.Execute(ctx, raw)
				check := value.Obj(result)
				if err == nil || check["selected_test_result"] != "fail" || check["process_joined"] != true {
					return fmt.Errorf("targeted regression did not execute and fail: %v, %v", check, err)
				}
				testedTarget = true
				return nil
			}
			if mode == "ci" {
				offerMalformedFormatArtifact(t, x)
				x.ci = func(head string) ([]any, []any, []any) {
					if head == firstHead {
						return fixtureRound(head, 1, false)
					}
					checks, runs, jobs := fixtureRound(head, 2, false)
					value.Obj(checks[0])["conclusion"] = "success"
					value.Obj(runs[0])["conclusion"] = "success"
					value.Obj(jobs[0])["conclusion"] = "success"
					return checks, runs, jobs
				}
			} else {
				x.f.iterationOptions = developmentIterationOptions([]any{
					value.Map{"skill": config.ValidationSkill},
					value.Map{"instructions": "Review the current implementation and regression test.", "role": "reviewer"},
				}, []any{value.Map{"instructions": "Verify the selected regression remains present in the final revision.", "role": "verifier"}})
			}
			status, err := x.f.run(nil)
			if err != nil || status["state"] != "blocked" || firstHead == "" || iterationReport(status)["iteration_complete"] != true ||
				draft.ready != 1 || x.created["draft"] != false || x.f.lastDevelop.Report["ready"] == true {
				t.Fatal("lost readiness response did not interrupt the original iteration", status, err, x.f.calls)
			}
			if value.Obj(status["development_pr"])["url"] != pr || initialReport(status)["initial_publication_complete"] != true ||
				x.f.calls[x.f.id+"/issue-alternatives/assessment"] != 1 || x.f.calls[x.f.id+"/implementation"] != 1 ||
				x.f.calls[x.f.id+"/commit-preparation"] != 1 || x.creates != 1 {
				t.Fatal("lost original issue-first development identity or first draft", status, x.f.calls)
			}
			head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
			if err != nil || head == firstHead {
				t.Fatal("repair did not publish a new commit", head, firstHead, err)
			}
			for path, want := range map[string]string{"first.go": fixedAnswer, "first_test.go": x.f.implementationEffects[1].Content} {
				data, err := tasks.Git(ctx, x.remote, "show", head+":"+path)
				if err != nil || string(data) != want {
					t.Fatal("ready candidate lacks the repaired code or regression", path, string(data), err)
				}
			}
			journal, err := publication.New(x.f.loc, x.f.last.Directory)
			if err != nil {
				t.Fatal(err)
			}
			pending := acceptanceReadinessOperation(t, journal, pr, "pending")
			proof := value.Obj(value.Obj(value.Obj(pending["request"])["approved"])["proof"])
			if mode == "ci" {
				assertAcceptanceCI(t, x, status, head)
				policy, err := policies.Read(ctx, x.f.last.Engine.Lifecycle)
				if !testedTarget || err != nil || len(policy.Questions) != 0 {
					t.Fatal("CI targeted test did not run without a decision question", testedTarget, err)
				}
			} else {
				finalizer := x.f.id + "/pr-iteration/own_pr/finalizers/0"
				if len(value.List(proof["local_validation"])) != 1 || x.f.calls[finalizer] != 1 ||
					value.Obj(x.f.observed[finalizer]["inputs"])["head"] != head {
					t.Fatal("local readiness lacked the selected regression or current finalizer evidence", proof, x.f.calls)
				}
			}
			reviewID := x.f.id + "/pr-iteration/own_pr/0"
			if mode == "local" {
				reviewID = x.f.id + "/pr-iteration/own_pr/1"
			}
			wantReviews := 2
			if mode == "local" {
				wantReviews = 1 // Failed predecessor prevents the initial review.
			}
			if x.f.calls[reviewID] != wantReviews || value.Obj(x.f.observed[reviewID]["inputs"])["head"] != head {
				t.Fatal("required affected review did not run on the repaired head", reviewID, x.f.calls)
			}
			if ops := x.operations(t); len(ops) != 2 || ops[0]["status"] != "verified" || ops[1]["status"] != "verified" {
				t.Fatal("first branch and draft must each have one verified operation", ops)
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
			report := iterationReport(status)
			if err != nil || status["id"] != x.f.id || status["state"] != "succeeded" || report["ready_at_completion"] != true ||
				report["ready"] != nil || report["observed_pr_draft"] != false || x.f.lastDevelop.Report["ready"] != true ||
				!value.Equal(calls, x.f.calls) || x.creates != 1 || draft.ready != 1 || draft.draft != 0 {
				t.Fatal("restart repeated paid siblings or publication", status, err, calls, x.f.calls)
			}
			verified := acceptanceReadinessOperation(t, journal, pr, "verified")
			receipt := value.Obj(verified["receipt"])
			if verified["operation_id"] != pending["operation_id"] || receipt["head"] != head ||
				!value.Equal(receipt, value.Obj(report["readiness"])["receipt"]) {
				t.Fatal("restart did not verify the original ready effect at the published repair", receipt, pending, verified)
			}
			after, err := owner.Read()
			if err != nil || !value.Equal(before["runs"], after["runs"]) {
				t.Fatal("restart reset or recharged consumed task allowances", err, before["runs"], after["runs"])
			}
		})
	}
}

func seedAcceptanceBug(t *testing.T, x *initialFixture) {
	t.Helper()
	ctx := context.Background()
	const original = "package first\nfunc answer() int { return 0 }\n"
	for path, content := range map[string]string{"first.go": original, "go.mod": x.f.implementationEffects[2].Content} {
		if err := os.WriteFile(filepath.Join(x.f.dir, path), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"add", "first.go", "go.mod"},
		{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-m", "Seed original regression"},
		{"push", "file://" + x.remote, "HEAD:refs/heads/main"},
	} {
		if _, err := tasks.Git(ctx, x.f.dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	tip, err := gitstate.Resolve(ctx, x.f.dir, "HEAD", "commit")
	if err != nil {
		t.Fatal(err)
	}
	x.f.tip = tip
	x.f.body = "Correct answer from zero to two and add TestRegression.\n- [ ] Preserve bytes"
	x.f.implementationEffects = []fileEffect{
		{Kind: "modify", Path: "first.go", Content: brokenAnswer, Expected: value.Hash([]byte(original)), Mode: 0644, ExpectedMode: 0644},
		x.f.implementationEffects[1],
	}
	x.f.beforeDevelop = func(r *Runtime) {
		if r.PR == "" {
			info, err := os.Stat(filepath.Join(r.Directory, "first.go"))
			if err == nil {
				x.f.implementationEffects[0].ExpectedMode = uint32(info.Mode().Perm())
			}
		}
	}
}

func acceptanceReadinessOperation(t *testing.T, journal publication.Journal, pr, state string) value.Map {
	t.Helper()
	ops, err := journal.Operations(pr)
	if err != nil {
		t.Fatal(err)
	}
	var found value.Map
	for _, op := range ops {
		if value.Obj(op["request"])["kind"] == publication.MarkReady {
			if found != nil || op["status"] != state || value.Obj(op["intent"]) == nil {
				t.Fatal("expected exactly one readiness send at the requested state", state, ops)
			}
			found = op
		}
	}
	if found == nil {
		t.Fatal("missing journaled readiness operation", state, ops)
	}
	return found
}

func assertAcceptanceCI(t *testing.T, x *initialFixture, status value.Map, head string) {
	t.Helper()
	ctx := context.Background()
	iteration := value.Obj(iterationReport(status)["iteration"])
	tasksOut := value.List(value.Obj(iteration["report"])["tasks"])
	if len(tasksOut) != 2 {
		t.Fatal("missing review and CI results", tasksOut)
	}
	ciReport := value.Obj(value.Obj(tasksOut[1])["report"])
	snapshot := value.Obj(ciReport["ci"])
	workflows := value.List(snapshot["workflows"])
	if ciReport["complete"] != true || snapshot["head"] != head || len(workflows) != 1 ||
		!value.Equal(value.Obj(workflows[0])["attempt"], 2) {
		t.Fatal("CI did not complete for the repaired head and actual attempt", head, ciReport)
	}

	var evidence value.Map
	for id, input := range x.f.observed {
		if strings.Contains(id, "/ci-repair/") && strings.HasSuffix(id, "/implementation") {
			evidence = value.Obj(value.Obj(input["inputs"])["ci_failure_evidence"])
			break
		}
	}
	failures := value.List(evidence["failures"])
	if len(failures) != 1 {
		t.Fatal("focused repair lacked its named failure", failures)
	}
	failure := value.Obj(failures[0])
	if failure["logs"] != "FAIL TestRegression: wrong result\n" || len(value.List(failure["failed_steps"])) != 1 {
		t.Fatal("focused repair lacked named relevant logs", failure)
	}
	artifacts := value.List(evidence["artifacts"])
	if len(artifacts) != 1 || value.Obj(artifacts[0])["ref"] != ignoredFormatArtifactRef {
		t.Fatal("the fixture did not offer the unrelated artifact", artifacts)
	}
	pushes := 0
	for _, op := range repairOperations(t, x) {
		if value.Obj(op["request"])["kind"] == "ci-repair-push" {
			pushes++
			if op["status"] != "verified" || value.Obj(op["receipt"])["head"] != head {
				t.Fatal("repair push lacks a verified receipt for the published head", op)
			}
		}
	}
	if pushes != 1 {
		t.Fatal("expected one CI repair push", pushes)
	}
	if err := x.f.last.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
		if len(value.Obj(value.Obj(m["go_ci_repairs"])["rounds"])) != 1 {
			return errors.New("repair budget was not retained on original request")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCurrentFixReview(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		out  Outcome
		want bool
	}{
		{name: "missing"},
		{name: "historical", out: Outcome{Complete: true, Historical: true}},
		{name: "incomplete", out: Outcome{currentReview: true}},
		{name: "current", out: Outcome{Complete: true, currentReview: true}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			out := Outcome{Report: value.Map{"tasks": []Outcome{test.out}}}
			if got := currentFixReview(out); got != test.want {
				t.Fatalf("currentFixReview = %t, want %t", got, test.want)
			}
		})
	}
}

func TestFixCyclesHistoricalReviewCannotCompleteIteration(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	selected := []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{
		"reviewers": []any{value.Map{"instructions": "Review historical code.", "schedule": "both"}},
	}}}
	x.f.iterationOptions = developmentIterationOptions(selected, []any{})
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] == true || x.created["draft"] != true {
		t.Fatal("historical review established completion", status, err)
	}
	if _, err := os.Stat(filepath.Join(x.f.last.Directory, "repair.go")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("historical review dispatched source edits", err)
	}
}

func TestFixCyclePublicationUsesCurrentReviewedHead(t *testing.T) {
	t.Parallel()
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
		} else if broken && strings.Contains(id, "/pr-iteration/") && !strings.HasSuffix(id, "/reconcile") && !strings.HasSuffix(id, "/implementation") && !strings.HasSuffix(id, "/commit-preparation") {
			report["findings"] = []any{value.Map{"path": "first.go", "description": "answer returns one but regression requires two"}}
		}
		return report
	}
	return x
}

func TestFixCyclesHistoricalFindingsRepairAndResume(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	head, err := gitstate.Resolve(context.Background(), x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
	if err != nil {
		t.Fatal(err)
	}
	body, err := tasks.Git(context.Background(), x.remote, "show", head+":first.go")
	if err != nil || string(body) != fixedAnswer {
		t.Fatal("interrupted original repair never reached the remote", string(body), err)
	}
}

func TestFixCyclesExhaustOriginalReviewBudget(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestVerifyFixReport(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		extra     value.Map
		status    string
		wantError string
	}{
		{name: "verified"},
		{name: "new finding", extra: value.Map{"findings": []any{value.Map{"description": "New finding"}}}, wantError: "lacks complete dispositions"},
		{name: "unresolved concerns", extra: value.Map{"concerns": []any{"Unresolved concern"}}, wantError: "lacks complete dispositions"},
		{name: "string concerns", extra: value.Map{"concerns": "Unresolved concern"}, wantError: "lacks complete dispositions"},
		{name: "object concerns", extra: value.Map{"concerns": value.Map{"unresolved": "Unresolved concern"}}, wantError: "lacks complete dispositions"},
		{name: "missing disposition", extra: value.Map{"dispositions": []any{}}, wantError: "lacks complete dispositions"},
		{name: "unverified finding", status: "unverified", wantError: "unverified finding prevents cycle completion"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			status := test.status
			if status == "" {
				status = "confirmed"
			}
			finding := value.Map{"id": "original", "description": "Original finding"}
			disposition := value.Map{
				"id": finding["id"], "status": status, "reason": "Checked source",
				"references": []any{"first.go"},
			}
			report := value.Merge(value.Map{"dispositions": []any{disposition}}, test.extra)
			confirmed, err := verifyFixReport(report, []any{finding})
			if test.wantError == "" {
				if err != nil || !value.Equal(confirmed, []any{finding}) {
					t.Fatal("valid disposition was not confirmed", confirmed, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.wantError) || len(confirmed) != 0 {
				t.Fatalf("verifyFixReport = (%v, %v), want refusal containing %q", confirmed, err, test.wantError)
			}
		})
	}
}

func TestFixCyclesMalformedVerifierConcernsBlockRepair(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Review current code.", "role": "reviewer"}}, []any{})
	verified := false
	x.f.semanticReport = func(id string, report value.Map) value.Map {
		if !strings.Contains(id, "/pr-iteration/") {
			return report
		}
		if !strings.Contains(id, "/finding-verification/") {
			report["findings"] = []any{value.Map{"description": "Original finding"}}
			return report
		}
		verified = true
		rows := []any{}
		for _, raw := range value.List(value.Obj(x.f.observed[id]["inputs"])["findings"]) {
			rows = append(rows, value.Map{"id": value.Obj(raw)["id"], "status": "false_positive", "reason": "Original finding is disproved.", "references": []any{"first.go"}})
		}
		report["dispositions"] = rows
		report["concerns"] = "The regression remains unresolved"
		return report
	}
	status, err := x.f.run(nil)
	if err != nil || !verified || iterationReport(status)["iteration_complete"] == true || x.created["draft"] != true {
		t.Fatal("verifier output escaped the unresolved evidence gate", status, err, verified)
	}
	for id := range x.f.calls {
		if strings.Contains(id, "/fix-repair/") {
			t.Fatal("unverified output admitted a managed repair", id)
		}
	}
}

func fixPublicationRecoveryWindow(t *testing.T, window string) {
	t.Helper()
	x := findingFixFixture(t)
	external := ""
	interrupted := false
	directory := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	x.f.beforeDevelop = func(r *Runtime) {
		r.integrationFault = func(phase string) error {
			wanted := "after-fix-repair-publication"
			if strings.HasPrefix(window, "prepared") {
				wanted = "after-fix-repair-preparation"
			}
			if window == "lease-rejected" {
				wanted = "before-ci-repair-push"
			}
			if phase != wanted || interrupted || r.PR == "" {
				return nil
			}
			interrupted = true
			if window == "prepared" {
				return errors.New("interrupt after durable unsent finding repair preparation")
			}
			var err error
			external, err = externalRepairPush(ctx, directory, x)
			if err != nil {
				return err
			}
			if window == "published" {
				return errors.New("interrupt before fix control receives verified push completion")
			}
			if window == "prepared-advanced" {
				return errors.New("interrupt unsent preparation after compatible remote advance")
			}
			return nil
		}
	}
	status, err := x.f.run(nil)
	if err != nil || !interrupted || window != "prepared" && external == "" || iterationReport(status)["iteration_complete"] == true {
		t.Fatal("actual publication recovery window was not exercised", status, err, external)
	}
	owner := x.implementationStore(t)
	before, err := owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	original := value.Map{}
	for _, operation := range repairOperations(t, x) {
		if value.Obj(operation["request"])["kind"] == "fix-repair-push" {
			original[value.String(operation["request_hash"])] = operation["request"]
		}
	}
	repairs := map[string]int{}
	for id, count := range x.f.calls {
		if strings.Contains(id, "/fix-repair/") && strings.HasSuffix(id, "/implementation") {
			repairs[id] = count
		}
	}
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true || len(repairs) != 1 {
		t.Fatal("original repair did not recover through integrated publication", status, err, x.f.calls)
	}
	after, err := owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	for run, raw := range value.Obj(before["runs"]) {
		prior := value.Obj(raw)
		current := value.Obj(value.Obj(after["runs"])[run])
		if !value.Equal(prior["limits"], current["limits"]) || len(value.List(prior["cycles"])) > len(value.List(current["cycles"])) {
			t.Fatal("recovery replaced original limits or consumed cycles", prior, current)
		}
		for cycle, charges := range value.Obj(prior["review_tasks"]) {
			for task, charge := range value.Obj(charges) {
				if !value.Equal(charge, value.Obj(value.Obj(current["review_tasks"])[cycle])[task]) {
					t.Fatal("recovery discarded an original native task charge", cycle, task)
				}
			}
		}
	}
	for id, count := range repairs {
		if count != 1 || x.f.calls[id] != count {
			t.Fatal("recovery repeated original semantic repair", repairs, x.f.calls)
		}
	}
	head, err := gitstate.Resolve(ctx, x.remote, "refs/heads/dk-workflows/"+x.f.id, "commit")
	if err != nil {
		t.Fatal(err)
	}
	if external != "" {
		if _, err = tasks.Git(ctx, x.remote, "merge-base", "--is-ancestor", external, head); err != nil {
			t.Fatal("recovery lost compatible external ancestry", err)
		}
	}
	body, err := tasks.Git(ctx, x.remote, "show", head+":first.go")
	if err != nil || string(body) != fixedAnswer {
		t.Fatal("recovery did not publish the original semantic repair", string(body), err)
	}
	for _, operation := range repairOperations(t, x) {
		if value.Obj(operation["request"])["kind"] == "fix-repair-push" {
			key := value.String(operation["request_hash"])
			if !value.Equal(original[key], operation["request"]) {
				t.Fatal("recovery replaced the original immutable publication identity", operation)
			}
			delete(original, key)
			wanted := "verified"
			if window == "lease-rejected" {
				wanted = "not_applied"
			}
			if window == "prepared-advanced" {
				wanted = "prepared"
			}
			if operation["status"] != wanted {
				t.Fatal("recovery changed or resent the original operation", wanted, operation)
			}
		}
	}
	if len(original) != 0 {
		t.Fatal("recovery lost the original publication", original)
	}
}

func TestFixCyclesPublicationRecoveryPrepared(t *testing.T) {
	t.Parallel()
	fixPublicationRecoveryWindow(t, "prepared")
}

func TestFixCyclesPublicationRecoveryPreparedAdvanced(t *testing.T) {
	t.Parallel()
	fixPublicationRecoveryWindow(t, "prepared-advanced")
}

func TestFixCyclesPublicationRecoveryPublished(t *testing.T) {
	t.Parallel()
	fixPublicationRecoveryWindow(t, "published")
}

func TestFixCyclesPublicationRecoveryLeaseRejected(t *testing.T) {
	t.Parallel()
	fixPublicationRecoveryWindow(t, "lease-rejected")
}

func TestFixCyclesAlternateRouteRetainsOuterRevisionPin(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = value.Map{"routes": value.Map{"own_pr": value.Map{"skill": "dk-workflows:dk-pr-review", "options": value.Map{"tasks": []any{value.Map{"instructions": "Review current source without fix routing.", "role": "reviewer"}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}}}
	external := ""
	directory := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	x.readMutation = func(value.Map) error {
		if external != "" || x.f.last == nil || x.f.id == "" {
			return nil
		}
		accepted := false
		if err := x.f.last.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
			accepted = value.Obj(value.Obj(m["tasks"])[x.f.id+"/pr-iteration/own_pr/0"])["state"] == "succeeded"
			return nil
		}); err != nil {
			return err
		}
		if accepted {
			var err error
			external, err = externalRepairPush(ctx, directory, x)
			return err
		}
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || external == "" || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 1 || iterationReport(status)["iteration_complete"] == true || !strings.Contains(value.String(status["error"]), "head_changed") {
		t.Fatal("alternate route accepted stale review after final-boundary push", status, err, external, x.f.calls)
	}
}

func TestFixDispositionProjectionPreservesChildIdentities(t *testing.T) {
	t.Parallel()
	finding := value.Map{"path": "first.go", "description": "Historical defect"}
	leaf := Outcome{ID: "original-review", Complete: true, currentReview: true, NativeEvidence: value.Map{"receipt": "original"}, Report: value.Map{"complete": true, "findings": []any{finding}}}
	composite := aggregate("reviewer-stage", []Outcome{leaf})
	answers := []any{value.Map{"proof": value.Map{"original": "answer-reference"}}}
	composite.Report["feedback_answers"] = answers
	ctx := context.WithValue(context.Background(), fixDispositionsKey{}, map[string]string{fixFindingID(leaf, finding): "verified-current-source"})
	projected := projectFixDispositions(ctx, []Outcome{composite})
	children, typed := projected[0].Report["tasks"].([]Outcome)
	if !typed || len(children) != 1 || children[0].ID != leaf.ID || !value.Equal(children[0].NativeEvidence, leaf.NativeEvidence) || !value.Equal(projected[0].Report["feedback_answers"], answers) {
		t.Fatal("projection changed child identities/types or discarded verified answer references", projected)
	}
	out := aggregate("owning-fix", projected)
	if len(fixFindings(out)) != 0 || !currentFixReview(out) || len(value.List(leaf.Report["findings"])) != 1 {
		t.Fatal("verified disposition failed convergence or mutated its original", out, leaf)
	}
}
