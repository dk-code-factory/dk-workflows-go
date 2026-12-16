package workflow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDevelopmentAssociatedManagedOriginalReassessment(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"requirements", "governing"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			testDevelopmentAssociatedManagedOriginalReassessment(t, change)
		})
	}
}

func testDevelopmentAssociatedManagedOriginalReassessment(t *testing.T, change string) {
	x := newInitialFixture(t)
	var ancestor string
	if change == "governing" {
		setup := x.f.runtimeSetup
		x.f.runtimeSetup = func(r *Runtime) error {
			if err := setup(r); err != nil {
				return err
			}
			if ancestor == "" {
				ancestor = filepath.Join(filepath.Dir(r.Directory), "AGENTS.md")
				return storage.Atomic(ancestor, []byte("Preserve parser bytes.\n"))
			}
			return nil
		}
	}
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect current parser.", "role": "reviewer"}}, []any{})
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != true {
		t.Fatal(status, err)
	}
	proof, err := x.f.last.developmentProof(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	old, err := x.f.last.Engine.Lifecycle.Outcome(value.Map{"result": value.Obj(value.Obj(proof["stages"])["comparison-0"])["result"]})
	if err != nil {
		t.Fatal(err)
	}
	owner := x.implementationStore(t)
	before, err := owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	calls := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(calls, x.f.calls) {
		t.Fatal("unchanged associated originals replayed", status, err)
	}
	if change == "requirements" {
		x.f.body += "\n- [ ] Support streaming input"
	} else if err = storage.Atomic(ancestor, []byte("Preserve parser bytes and streaming callback order.\n")); err != nil {
		t.Fatal(err)
	}
	x.f.designA = "Replace the parser with a streaming state machine"
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	q := value.Obj(issueAlternativesReport(status)["question"])
	if err != nil || issueAlternativesReport(status)["prerequisite"] != "selection" || q["previous"] != "a" || q["previous_proof"] != value.MustDigest(proof) || x.f.calls[x.f.id+"/issue-alternatives/comparison-0"] != 2 {
		t.Fatal("managed original reassessment did not reach sourced choice", status, err, x.f.calls)
	}
	x.f.answer(q, "a")
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] == true || !strings.Contains(value.String(status["error"]), "needs-refresh") || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 1 {
		t.Fatal("new original proof bypassed consumed PR refresh gate", status, err)
	}
	status, err = x.f.run(&tasks.Continuation{Retry: true})
	if err != nil || iterationReport(status)["iteration_complete"] != true || x.creates != 1 || value.Obj(status["development_pr"])["url"] != "https://github.com/o/r/pull/9" || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 2 {
		t.Fatal("chosen explicit reassessment did not continue original draft", status, err)
	}
	after, err := owner.Read()
	beforeRun := value.Obj(value.Obj(before["runs"])[x.f.id])
	afterRun := value.Obj(value.Obj(after["runs"])[x.f.id])
	if err != nil || !value.Equal(beforeRun["limits"], afterRun["limits"]) || len(value.List(afterRun["cycles"])) <= len(value.List(beforeRun["cycles"])) || len(value.List(afterRun["cycles"])) > value.Int(value.Obj(afterRun["limits"])["review_cycles"]) {
		t.Fatal("reassessment reset original limits or consumed cycles", beforeRun, afterRun, err)
	}
	for cycle, original := range value.Obj(beforeRun["review_tasks"]) {
		expected := value.Obj(value.Clone(original))
		current := value.Obj(value.Obj(afterRun["review_tasks"])[cycle])
		if cycle == x.f.id {
			// The newly eligible human resolution consumes its original run's
			// ordinary cycle; every previously charged task remains unchanged.
			resolution := tasks.Key(owner.Subject, x.f.id+"/issue-alternatives/resolution-0", "dk-workflows:dk-issue-alternatives", nil)
			if !value.Text(current[resolution]) || x.f.calls[x.f.id+"/issue-alternatives/resolution-0"] != 1 {
				t.Fatal("new human resolution lacks its original budget charge", current)
			}
			expected[resolution] = current[resolution]
		}
		if !value.Equal(expected, current) {
			t.Fatal("original consumed cycle was replaced", cycle, expected, current)
		}
	}
	retained, err := x.f.last.Engine.Lifecycle.Outcome(value.Map{"result": value.Obj(value.Obj(proof["stages"])["comparison-0"])["result"]})
	if err != nil || !bytes.Equal(old, retained) {
		t.Fatal("original comparison was replaced", err)
	}
}

func manuallyAssociatedInitialFixture(t *testing.T, originless ...bool) *initialFixture {
	t.Helper()
	local := len(originless) != 0 && originless[0]
	return configuredManualInitialFixture(t, local, nil)
}

func configuredManualInitialFixture(t *testing.T, local bool, configure func(*initialFixture)) *initialFixture {
	t.Helper()
	x := newInitialFixture(t)
	x.f.publication = nil
	if local {
		x.f.originless = true
		if _, err := tasks.Git(context.Background(), x.f.dir, "remote", "remove", "origin"); err != nil {
			t.Fatal(err)
		}
	}
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect existing draft.", "role": "reviewer"}}, []any{})
	if configure != nil {
		configure(x)
	}
	status, err := x.f.run(nil)
	if err != nil || issueAlternativesReport(status)["prerequisite"] != "draft" || x.creates != 0 {
		t.Fatal(status, err)
	}
	head, err := gitstate.Resolve(context.Background(), x.f.last.Directory, "HEAD", "commit")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Git(context.Background(), x.f.last.Directory, "push", x.remote, head+":refs/heads/dk-workflows/"+x.f.id); err != nil {
		t.Fatal(err)
	}
	x.created = value.Map{"id": 91, "number": 9, "html_url": "https://github.com/o/r/pull/9", "state": "open", "merged": false, "draft": true, "user": value.Map{"id": 7}, "head": value.Map{"sha": head, "ref": "dk-workflows/" + x.f.id, "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": x.f.tip, "ref": "main", "repo": value.Map{"full_name": "o/r"}}}
	calls := value.Clone(x.f.calls)
	m := x.f.manager()
	_, err = m.LinkDevelopmentPR(context.Background(), x.f.id, "https://github.com/o/r/pull/9")
	closeIssueAlternativeManager(t, m)
	if err != nil || !value.Equal(calls, x.f.calls) || x.creates != 0 || len(x.operations(t)) != 0 {
		t.Fatal("association executed work or acquired publication authority", err, x.f.calls)
	}
	return x
}

func TestDevelopmentManualAssociationExplicitResume(t *testing.T) {
	t.Parallel()
	x := manuallyAssociatedInitialFixture(t)
	status, err := x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 1 || x.creates != 0 || len(x.operations(t)) != 0 {
		t.Fatal("explicit original semantic authority did not run selected existing-draft work", status, err, x.f.calls)
	}
	original, err := plugin.RetainedDevelopment(x.f.loc, x.f.id)
	if err != nil || original.Development.InitialPublication != nil {
		t.Fatal("manual association fabricated initial publication authority", original, err)
	}
	calls := value.Clone(x.f.calls)
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || !value.Equal(calls, x.f.calls) {
		t.Fatal("manual continuation replayed originals", status, err)
	}
}

func TestDevelopmentManualAssociationTerminalRestoration(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"closed", "merged", "deleted"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			x := manuallyAssociatedInitialFixture(t)
			open := value.Clone(x.created).(value.Map)
			switch change {
			case "closed":
				x.created["state"] = "closed"
			case "merged":
				x.created["state"], x.created["merged"] = "closed", true
			case "deleted":
				value.Obj(x.created["head"])["repo"] = nil
			}
			calls := value.Clone(x.f.calls)
			status, err := x.f.run(&tasks.Continuation{})
			if err != nil || iterationReport(status)["iteration_complete"] == true || !value.Equal(calls, x.f.calls) {
				t.Fatal("terminal manual association executed work", status, err)
			}
			control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
			if err != nil {
				t.Fatal(err)
			}
			var retained value.Map
			if err := control.InspectPolicies(context.Background(), func(m value.Map) error {
				retained = value.Obj(value.Clone(m["go_initial_publication_stop"]))
				return nil
			}); err != nil || !value.Equal(retained["version"], 2) || retained["request"] != x.f.id || !value.Text(retained["association"]) || !strings.Contains(value.String(status["error"]), value.String(retained["code"])) {
				t.Fatal("actual terminal observation was not retained with manual admission", retained, status, err)
			}
			x.created = open
			for i := 0; i < 2; i++ {
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || !value.Equal(calls, x.f.calls) || !strings.Contains(value.String(status["error"]), "original development iteration stopped") || x.creates != 0 || len(x.operations(t)) != 0 {
					t.Fatal("restoration erased manual terminal authority", status, err, x.f.calls)
				}
			}
		})
	}
}

func requireDevelopmentIterationAssociation(x *initialFixture, creates int) error {
	original, err := plugin.RetainedDevelopment(x.f.loc, x.f.id)
	if err != nil || original.LinkedPR != "https://github.com/o/r/pull/9" || creates != 1 {
		return errors.Join(fmt.Errorf("iteration started before durable association: observed creates=%d", creates), err)
	}
	return nil
}

func TestDevelopmentIterationSDKCallbackFailureRetiresOwner(t *testing.T) {
	x := newInitialFixture(t)
	failureMode := os.Getenv("DK_DEVELOP_CALLBACK_FAILURE_MODE")
	blockedEntered := make(chan struct{}, 1)
	if failureMode == "early-runner" {
		x.f.runtimeSetup = func(*Runtime) error { return errors.New("runner failed before expected SDK callback") }
	}
	if failureMode == "blocked-before-callback" {
		x.f.beforeDevelop = func(r *Runtime) {
			r.Engine.BeforeWorkspace = func(ctx context.Context, _ Request) error {
				select {
				case blockedEntered <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return ctx.Err()
			}
		}
	}
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Inspect existing draft.", "role": "reviewer"}}, []any{})
	type returned struct {
		normal bool
		err    error
	}
	completion := make(chan returned, 1)
	nativeResult := make(chan value.Map, 1)
	x.f.nativeResult = func(request Request, result value.Map) error {
		if strings.Contains(request.ID, "/pr-iteration/") && failureMode != "missing-native-result" {
			nativeResult <- result
		}
		return nil
	}
	x.f.backendReturned = func(id string, normal bool, err error) {
		if strings.Contains(id, "/pr-iteration/") {
			completion <- returned{normal, err}
		}
	}
	x.f.semanticResult = func(id string, report value.Map) (value.Map, error) {
		if strings.Contains(id, "/pr-iteration/") {
			// Exercise the same durable association assertion with a deliberate
			// mismatching observed counter, without performing another create.
			return nil, requireDevelopmentIterationAssociation(x, 0)
		}
		return report, nil
	}
	// Construct on the owning test goroutine; no unobserved manager-ready
	// callback is needed before this test can cancel and join its own runner.
	m := x.f.manager()
	finished := make(chan struct{})
	var run developmentFixtureRun
	go func() {
		defer close(finished)
		run.status, run.err = x.f.runWithManager(m, nil)
		run.returned = true
	}()
	defer func() {
		closeIssueAlternativeManager(t, m)
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		select {
		case <-finished:
		case <-cleanup.Done():
			t.Error("asynchronous callback fixture did not join after bounded manager shutdown", cleanup.Err())
		}
	}()
	if marker := os.Getenv("DK_DEVELOP_CALLBACK_JOIN_MARKER"); marker != "" {
		t.Cleanup(func() {
			select {
			case <-finished:
			default:
				t.Error("failed parent observation did not join fixture")
				return
			}
			control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
			if err != nil {
				t.Error(err)
				return
			}
			unlock, err := storage.TryLockExisting(filepath.Join(control.Root, ".lock"))
			if err != nil {
				t.Error("failed parent observation retained workflow owner", err)
				return
			}
			unlock()
			if err := storage.Atomic(marker, []byte("async fixture joined; workflow owner retired")); err != nil {
				t.Error(err)
			}
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if failureMode == "blocked-before-callback" {
		// Establish actual entry before testing failure of a short observation.
		// Cancellation must release this live blocked assignment and its owner.
		if _, err := awaitDevelopmentObservation(ctx, blockedEntered, finished, &run); err != nil {
			cancel()
			t.Fatal("SDK callback blocking stimulus was not entered", err)
		}
		cancel()
		ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
	}
	defer cancel()
	observed, err := awaitDevelopmentObservation(ctx, completion, finished, &run)
	if err != nil {
		t.Fatal("SDK callback observation failed", err)
	}
	if !observed.normal {
		t.Fatal("SDK callback exited without returning through the native result boundary")
	}
	if observed.err == nil || !strings.Contains(observed.err.Error(), "iteration started before durable association") {
		t.Fatal("callback did not return its actual assertion failure", observed.err)
	}
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("callback runner observation failed", ctx.Err())
	}
	if !run.returned || run.err != nil {
		t.Fatal("callback runner did not return its actual result", run.returned, run.err)
	}
	native, err := awaitDevelopmentObservation(ctx, nativeResult, finished, &run)
	if err != nil {
		t.Fatal("native SDK result observation failed", err)
	}
	if !value.Text(native["taskId"]) || value.Obj(native["cost"])["status"] != "failed" {
		t.Fatal("SDK did not complete the original failed callback task", native)
	}
	control, err := tasks.OpenWorkflow(x.f.loc, x.f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := storage.TryLockExisting(filepath.Join(control.Root, ".lock"))
	if err != nil {
		t.Fatal("failed SDK callback retained owner after task termination", err)
	}
	unlock()
	status, err := m.StatusContext(context.Background(), x.f.id)
	if err != nil || !strings.Contains(value.String(status["error"]), "iteration started before durable association") || status["state"] == "running" || status["state"] == "queued" || x.creates != 1 || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 1 {
		t.Fatal("callback failure lost actual error or retirement", status, err)
	}
}

func TestDevelopmentManualAssociationChildTerminalSurvivesRestoration(t *testing.T) {
	t.Parallel()
	x := manuallyAssociatedInitialFixture(t)
	observed := false
	x.f.beforeDevelop = func(r *Runtime) {
		before := r.Engine.BeforeWorkspace
		r.Engine.BeforeWorkspace = func(ctx context.Context, request Request) error {
			if !observed && strings.Contains(request.ID, "/pr-iteration/own_pr/0") {
				observed = true
				open := value.Clone(x.created).(value.Map)
				x.created["state"] = "closed"
				err := before(ctx, request)
				x.created = open
				var lifecycle *github.LifecycleError
				if !errors.As(err, &lifecycle) || lifecycle.Code != "pr_closed" {
					return fmt.Errorf("manual child did not observe actual typed closed PR: %w", err)
				}
				return err
			}
			return before(ctx, request)
		}
	}
	status, err := x.f.run(&tasks.Continuation{})
	if err != nil || !observed || iterationReport(status)["iteration_complete"] == true || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 0 {
		t.Fatal("manual child typed terminal boundary was not enforced", status, err)
	}
	calls := value.Clone(x.f.calls)
	x.f.beforeDevelop = nil
	for i := 0; i < 2; i++ {
		status, err = x.f.run(&tasks.Continuation{})
		if err != nil || !value.Equal(calls, x.f.calls) || !strings.Contains(value.String(status["error"]), "original development iteration stopped") || x.creates != 0 || len(x.operations(t)) != 0 {
			t.Fatal("restored manual PR erased actual child terminal stop", status, err)
		}
	}
}

func TestDevelopmentManualOriginlessOriginalStoreScope(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.originless, x.f.publication = true, nil
	if _, err := tasks.Git(context.Background(), x.f.dir, "remote", "remove", "origin"); err != nil {
		t.Fatal(err)
	}
	status, err := x.f.run(nil)
	if err != nil || !strings.Contains(value.String(status["error"]), "repository decisions require canonical remote identity") || x.f.calls[x.f.id+"/issue-alternatives/assessment"] != 0 || x.creates != 0 || len(x.operations(t)) != 0 {
		t.Fatal("originless normalization invented remote bootstrap evidence", status, err, x.f.calls)
	}
	r := x.f.last
	owner, err := tasks.NewImplementationStore(x.f.loc, r.Repository, "", r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	store, err := r.decisionStore()
	if err != nil || store.Repository != owner.Subject["repository"] || !strings.HasPrefix(r.Repository, "path:") || r.Repository != r.DevelopmentRepository {
		t.Fatal("local decision subject changed original settings scope", r.Repository, store, err)
	}
	pr := *r
	pr.Repository, pr.PR = "github.com/o/r", "https://github.com/o/r/pull/9"
	prStore, err := pr.decisionStore()
	if err != nil || prStore.Repository != "github.com/o/r" || prStore.Root == store.Root {
		t.Fatal("canonical PR inherited original local storage subject", prStore, err)
	}
	bad := *r
	bad.Repository = "path:relative"
	if _, err := bad.decisionStore(); err == nil {
		t.Fatal("relative source path manufactured a local subject")
	}
}

func TestDevelopmentManualAssociationOriginalGateAndPermission(t *testing.T) {
	t.Parallel()
	for _, constraint := range []string{"gate", "permission"} {
		t.Run(constraint, func(t *testing.T) {
			t.Parallel()
			x := configuredManualInitialFixture(t, false, func(x *initialFixture) {
				if constraint == "gate" {
					x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Apply follow-up under original gate.", "role": "implementation"}}, []any{})
					x.f.iterationEffects = []fileEffect{{Kind: "add", Path: "followup.go", Content: "package first\n", Mode: 0644}}
					x.f.additionalPolicies = []policies.Policy{{ID: "followup", Source: policies.Source{Kind: "request", Quote: "Ask before implementation changes."}, Instruction: "Ask before implementation changes.", Scope: policies.Scope{Modes: []string{"implementation"}, Paths: []decisions.Selector{{Kind: "file", Path: "followup.go"}}}, Interpretation: "structured"}}
				}
			})
			if constraint == "permission" {
				x.deny = true
			}
			status, err := x.f.run(&tasks.Continuation{})
			if err != nil || iterationReport(status)["iteration_complete"] == true || x.creates != 0 || len(x.operations(t)) != 0 {
				t.Fatal("manual link expanded original gate or permission", status, err)
			}
			if constraint == "gate" {
				if _, err := os.Stat(filepath.Join(x.f.last.Directory, "followup.go")); !os.IsNotExist(err) {
					t.Fatal("manual association bypassed original human gate", err)
				}
				state, err := policies.Read(context.Background(), x.f.last.Engine.Lifecycle)
				if err != nil || len(state.Questions) != 1 {
					t.Fatal("original scoped question missing or duplicated", state, err)
				}
			} else if x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 0 {
				t.Fatal("permission refusal dispatched selected native work", x.f.calls)
			}
			calls := value.Clone(x.f.calls)
			status, err = x.f.run(&tasks.Continuation{})
			if err != nil || !value.Equal(calls, x.f.calls) || iterationReport(status)["iteration_complete"] == true {
				t.Fatal("silence or denied permission replayed manual work", status, err)
			}
			if constraint == "permission" {
				x.deny = false
				status, err = x.f.run(&tasks.Continuation{})
				if err != nil || iterationReport(status)["iteration_complete"] != true || x.creates != 0 || len(x.operations(t)) != 0 {
					t.Fatal("restored current permission lost original semantic authority", status, err)
				}
			}
		})
	}
}

func TestDevelopmentSDKCallbackObservationFailurePaths(t *testing.T) {
	for _, mode := range []string{"early-runner", "blocked-before-callback", "missing-native-result"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDevelopmentIterationSDKCallbackFailureRetiresOwner$", "-test.timeout=44s")
			marker := filepath.Join(root, "joined")
			child.Env = append(os.Environ(), "DK_DEVELOP_CALLBACK_FAILURE_MODE="+mode, "DK_DEVELOP_CALLBACK_JOIN_MARKER="+marker)
			child.WaitDelay = time.Second
			output, err := child.CombinedOutput()
			message := "SDK callback observation failed"
			if mode == "missing-native-result" {
				message = "native SDK result observation failed"
			}
			if err == nil || ctx.Err() != nil || !strings.Contains(string(output), message) || strings.Contains(string(output), "test timed out") {
				t.Fatal("parent observation did not report the actual absent callback and retire normally", err, ctx.Err(), string(output))
			}
			raw, err := os.ReadFile(marker)
			if err != nil || string(raw) != "async fixture joined; workflow owner retired" {
				t.Fatal("failed observation stranded asynchronous fixture or owner", string(raw), err, string(output))
			}
		})
	}
}

// Closing finished publishes the genuine returned status, including failures
// before SDK entry. A missing delivery stays a failure even after runner exit.
type developmentFixtureRun struct {
	status   value.Map
	err      error
	returned bool
}

func awaitDevelopmentObservation[T any](ctx context.Context, event <-chan T, finished <-chan struct{}, run *developmentFixtureRun) (T, error) {
	var zero T
	select {
	case observed := <-event:
		return observed, nil
	case <-finished:
		// An event sent before termination can race selection of finished.
		select {
		case observed := <-event:
			return observed, nil
		default:
		}
		if !run.returned {
			return zero, errors.New("fixture runner exited without returning an outcome")
		}
		return zero, errors.Join(fmt.Errorf("runner finished before expected observation: state=%s error=%s", run.status["state"], run.status["error"]), run.err)
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}
