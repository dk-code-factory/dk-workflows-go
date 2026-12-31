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

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func fixtureRound(head string, attempt int, pending bool) ([]any, []any, []any) {
	checks, jobs := []any{}, []any{}
	for n, name := range []string{"failed", "sibling"} {
		status, conclusion := "completed", "success"
		if n == 0 {
			conclusion = "failure"
		} else if pending {
			status, conclusion = "in_progress", ""
		}
		id := attempt*100 + n
		checks = append(checks, value.Map{"id": id, "head_sha": head, "name": name, "status": status, "conclusion": conclusion, "app": value.Map{"slug": "github-actions", "id": 7}})
		jobs = append(jobs, value.Map{"id": id, "run_id": 11, "run_attempt": attempt, "head_sha": head, "name": name, "status": status, "conclusion": conclusion, "check_run_url": fmt.Sprintf("https://api.github.com/repos/o/r/check-runs/%d", id)})
	}
	status := "completed"
	if pending {
		status = "in_progress"
	}
	return checks, []any{value.Map{"id": 11, "workflow_id": 7, "run_attempt": attempt, "head_sha": head, "status": status, "conclusion": "failure"}}, jobs
}

func TestDevelopmentCIRoundBlocksRepairUntilAllChecksTerminate(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Apply the follow-up repair.", "role": "implementation"}, value.Map{"instructions": "Review the follow-up repair.", "role": "reviewer"}}, []any{})
	x.f.iterationEffects = []fileEffect{{Kind: "add", Path: "repair.go", Content: "package first\n", Mode: 0644}}
	pending := true
	x.ci = func(head string) ([]any, []any, []any) { return fixtureRound(head, 1, pending) }
	status, err := x.f.run(nil)
	id := x.f.id + "/pr-iteration/own_pr/0"
	if err != nil || x.f.calls[id] != 0 || iterationReport(status)["iteration_complete"] != false || !strings.Contains(value.String(status["error"]), "published CI head/attempt is incomplete") {
		t.Fatal("failed check started repair while sibling pending", status, err, x.f.calls)
	}
	if _, err = os.Stat(filepath.Join(x.f.last.Directory, "repair.go")); !os.IsNotExist(err) {
		t.Fatal("blocked implementation wrote source", err)
	}
	pending = false
	status, err = x.f.run(&tasks.Continuation{})
	if err != nil || iterationReport(status)["iteration_complete"] != true || x.f.calls[id] != 1 || x.creates != 1 {
		t.Fatal("terminal round did not resume original repair", status, err, x.f.calls)
	}
	if raw, err := os.ReadFile(filepath.Join(x.f.last.Directory, "repair.go")); err != nil || string(raw) != "package first\n" {
		t.Fatal(string(raw), err)
	}
}

func TestDevelopmentCIRoundRechecksAttemptAtSourceEffect(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Apply the follow-up repair.", "role": "implementation"}}, []any{})
	x.f.iterationEffects = []fileEffect{{Kind: "add", Path: "repair.go", Content: "package first\n", Mode: 0644}}
	attempt, pending := 1, false
	x.ci = func(head string) ([]any, []any, []any) { return fixtureRound(head, attempt, pending) }
	x.f.nativeCall = func(_ context.Context, id string, _ agents.Request) error {
		if strings.Contains(id, "/pr-iteration/") {
			attempt, pending = 2, true
		}
		return nil
	}
	status, err := x.f.run(nil)
	if err != nil || iterationReport(status)["iteration_complete"] != false || x.f.calls[x.f.id+"/pr-iteration/own_pr/0"] != 1 {
		t.Fatal(status, err, x.f.calls)
	}
	if _, err = os.Stat(filepath.Join(x.f.last.Directory, "repair.go")); !os.IsNotExist(err) {
		t.Fatal("new pending attempt did not stop source effect", err)
	}
}

func TestDevelopmentCIRoundKeepsTargetedTestsAvailableWhilePending(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Apply the follow-up repair.", "role": "implementation"}}, []any{})
	x.ci = func(head string) ([]any, []any, []any) { return fixtureRound(head, 1, true) }
	calls := 0
	previous := x.f.runtimeSetup
	x.f.runtimeSetup = func(r *Runtime) error {
		if err := previous(r); err != nil || r.PR == "" {
			return err
		}
		op := ValidationOperation{ID: "selected", Revision: "v1", Kind: TargetedTest, Effect: ValidationTestEffect, Paths: []string{"first.go"}, Tests: []SelectedTest{{Path: "first.go", Name: "TestSelected"}}, Execute: func(context.Context) (value.Map, error) {
			calls++
			return value.Map{"result": "pass"}, nil
		}}
		r.Validation = &ValidationBroker{Config: r.Engine.Config, Repository: r.Repository, Directory: r.Directory, Operations: []ValidationOperation{op}}
		return nil
	}
	x.f.afterDevelop = func(r *Runtime, _ Outcome) error {
		if r.PR == "" {
			return nil
		}
		original, err := plugin.RetainedDevelopment(x.f.loc, x.f.id)
		if err != nil {
			return err
		}
		out, err := r.runValidation(context.Background(), Request{ID: x.f.id + "/targeted", Invocation: config.Invocation{Skill: config.ValidationSkill}, Inputs: value.Map{"operation": "selected"}, Validation: original.Validation, ValidationProfile: original.SelectedValidation, DecisionPolicies: original.SelectedPolicies})
		if err == nil && !out.Complete {
			return fmt.Errorf("targeted controller incomplete: %v", out)
		}
		return err
	}
	status, err := x.f.run(nil)
	if err != nil || calls != 1 || iterationReport(status)["iteration_complete"] != false || iterationReport(status)["ready"] != false {
		t.Fatal("targeted test was gated on CI repair admission", status, err, calls)
	}
}

func TestDevelopmentCIRoundKeepsResolvedLocalModeLocal(t *testing.T) {
	t.Parallel()
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	local, err := loader.Validation("github.com/o/r", "", &config.ValidationOptions{BroadLocation: "local"})
	if err != nil {
		t.Fatal(err)
	}
	r := Runtime{PR: "https://github.com/o/r/pull/1", Engine: &Engine{Config: loader}, Repository: "github.com/o/r"}
	request := Request{ID: "local-repair", ValidationProfile: &local, development: &developmentAuthority{Original: plugin.Input{SelectedValidation: &local}}}
	for _, mode := range []string{"isolated", "isolated_and_ci", "ci_only"} {
		ctx, _ := isolatedFixture(t, mode, isolationFixtureImage)
		if selected, err := r.developmentCIRound(ctx, request); err != nil || selected != (mode != "isolated") {
			t.Fatal(mode, selected, err)
		}
	}
	// There is deliberately no API adapter: local admission must not poll CI.
	if err = r.requireCIRound(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	original, err := loader.Validation("github.com/o/r", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.development.Original.SelectedValidation = &original
	if selected, err := r.developmentCIRound(context.Background(), request); err != nil || !selected {
		t.Fatal("later local profile relaxed original CI constraint", selected, err)
	}
}

func TestDevelopmentCIRoundStandaloneWriteCapabilityRechecksAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newIssueAlternativeFixture(t)
	f.policy = implementationUnrelatedPolicy()
	status, err := f.run(nil)
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	m := f.manager()
	defer closeIssueAlternativeManager(t, m)
	if _, err = m.LinkDevelopmentPR(ctx, f.id, "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	f.bound = true
	loader := config.Loader{Locations: f.loc}
	profile, err := loader.Validation("github.com/o/r", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{Engine: &Engine{Config: loader}, Locations: f.loc, API: f.api(), Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: f.dir}
	r.Bind()
	request := Request{ID: f.id + "/bounded-edit", Role: "implementation", ValidationProfile: &profile, Inputs: value.Map{}}
	request, err = r.attachDevelopment(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	request, err = r.RefreshStageContext(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.requireCIRound(ctx, request); err != nil {
		t.Fatal(err)
	}
	tools, err := r.RepositoryToolsContext(ctx, true, request)
	if err != nil {
		t.Fatal(err)
	}
	base := r.API
	r.API = decisionAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
		result, err := base.Call(ctx, method, path, body)
		if err == nil && strings.Contains(path, "/check-runs?") {
			check := value.Obj(value.List(value.Obj(result)["check_runs"])[0])
			check["status"], check["conclusion"] = "in_progress", nil
		}
		return result, err
	})
	for _, tool := range tools {
		if tool.Name != "write_file" {
			continue
		}
		_, err = tool.Execute(ctx, json.RawMessage(`{"path":"repair.go","content":"package first\n","expected_sha256":""}`))
		if err == nil || !strings.Contains(err.Error(), "published CI head/attempt is incomplete") {
			t.Fatal("standalone write reused terminal admission", err)
		}
		if _, err = os.Stat(filepath.Join(f.dir, "repair.go")); !os.IsNotExist(err) {
			t.Fatal("pending standalone check did not stop source effect", err)
		}
		return
	}
	t.Fatal("standalone write capability missing")
}

func TestDevelopmentCIRoundTerminalReadStopsHeldEffectAfterRestoration(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Hold the selected source effect.", "role": "implementation"}}, []any{})
	armed, closed, swallowed, rejectedAgain := false, false, false, false
	x.readMutation = func(pr value.Map) error {
		if closed {
			pr["state"] = "closed"
		}
		return nil
	}
	x.ci = func(head string) ([]any, []any, []any) {
		if armed {
			// The pre-snapshot lifecycle read and outer source gate saw open.
			// Only the CI gate's direct post-snapshot observer sees closure.
			closed = true
		}
		return fixtureRound(head, 1, false)
	}
	x.f.nativeCall = func(ctx context.Context, id string, native agents.Request) error {
		if !strings.Contains(id, "/pr-iteration/") {
			return nil
		}
		for _, tool := range native.Agent.Tools {
			if tool.Name != "apply_file_effect" {
				continue
			}
			armed = true
			raw, _ := json.Marshal(fileEffect{Kind: "add", Path: "held.go", Content: "package first\n", Mode: 0644})
			_, err := tool.Execute(ctx, raw)
			var terminal *github.LifecycleError
			swallowed = errors.As(err, &terminal) && terminal.Code == "pr_closed"
			armed, closed = false, false
			// A model can handle a tool error and use a fresh caller context.
			_, err = tool.Execute(context.Background(), raw)
			rejectedAgain = err != nil && strings.Contains(err.Error(), "stopped")
			return nil
		}
		return errors.New("held source effect capability missing")
	}
	status, err := x.f.run(nil)
	if err != nil || !swallowed || !rejectedAgain || iterationReport(status)["iteration_complete"] != false {
		t.Fatal("CI-gate terminal observation lost original stop", status, err, swallowed, rejectedAgain)
	}
	if _, err = os.Stat(filepath.Join(x.f.last.Directory, "held.go")); !os.IsNotExist(err) {
		t.Fatal("restored lifecycle revived held source effect", err)
	}
	if err = x.f.last.Engine.Lifecycle.InspectPolicies(context.Background(), func(m value.Map) error {
		if value.Obj(m["go_initial_publication_stop"])["code"] != "pr_closed" {
			return errors.New("terminal CI observation was not retained")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Integration tests supply a typed original authority and exercise real owned
// Git effects; semantic alternative/native-receipt admission is covered by the
// development fixtures above and existing independent conflict fixtures.
func integrationCIRound(t *testing.T, r *Runtime, request Request, pending *bool) Request {
	t.Helper()
	profile, err := r.Engine.Config.Validation(r.Repository, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	id := tasks.ID()
	control, err := tasks.CreateWorkflow(context.Background(), r.Locations, id, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if err = control.Admit(context.Background(), "typed original integration authority"); err != nil {
		t.Fatal(err)
	}
	original := plugin.Input{Development: &plugin.DevelopmentOptions{LinkPR: true}, SelectedDevelopment: &plugin.DevelopmentAdmission{Version: 1, InputDigest: value.Hash([]byte(t.Name()))}, LinkedRepository: r.Repository, LinkedPR: r.PR, SelectedValidation: &profile}
	request.ValidationProfile = &profile
	request.development = &developmentAuthority{ID: id, Original: original, Control: control, Resolver: policies.Resolver{Locations: r.Locations, Repository: r.Repository, Directory: r.Directory}, Current: func(ctx context.Context) error {
		return plugin.CheckDevelopmentIterationStop(ctx, control, id, original)
	}}
	base := r.API
	r.API = decisionAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
		switch {
		case method == "POST" && path == "graphql" && strings.Contains(value.String(body["query"]), "requiredStatusChecks"):
			return value.Map{"data": value.Map{"repository": value.Map{"ref": value.Map{"name": "main", "branchProtectionRule": nil}}}}, nil
		case strings.HasPrefix(path, "repos/o/r/rules/branches/main?"):
			return []any{}, nil
		case strings.HasPrefix(path, "repos/o/r/actions/runs?"):
			return value.Map{"total_count": 0, "workflow_runs": []any{}}, nil
		}
		result, err := base.Call(ctx, method, path, body)
		if err == nil && strings.Contains(path, "/check-runs?") {
			for _, raw := range value.List(value.Obj(result)["check_runs"]) {
				check := value.Obj(raw)
				check["app"] = value.Map{"slug": "fixture", "id": 7}
				if *pending {
					check["status"], check["conclusion"] = "in_progress", nil
				}
			}
		}
		return result, err
	})
	return request
}

func ownIntegrationFile(t *testing.T, r *Runtime, path, content string) {
	t.Helper()
	ctx := integrationTestContext(t)
	before, err := r.Workspace.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, path), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	after, err := gitstate.InspectWorkspace(ctx, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Workspace.AcceptOwned(ctx, before, after, []string{path}); err != nil {
		t.Fatal(err)
	}
}

func TestDevelopmentCIRoundIntegrationRechecksBeforeActualFileEffect(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t)
	pending := false
	request = integrationCIRound(t, r, request, &pending)
	ownIntegrationFile(t, r, "a", "owned local change\n")
	integrationPush(t, f, "b", "external compatible change\n")
	before, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if err != nil {
		t.Fatal(err)
	}
	fired := false
	r.integrationFault = func(phase string) error {
		if phase == "before-effects" {
			// All preparation gates saw terminal CI; the next actual source
			// effect must notice a same-head check becoming pending.
			pending, fired = true, true
		}
		return nil
	}
	_, err = r.ReconcileExternal(ctx, "semantic", request)
	if err == nil || !fired || !strings.Contains(err.Error(), "published CI head/attempt is incomplete") {
		t.Fatal("integration bypassed new pending CI", err, fired)
	}
	after, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if err != nil || after != before {
		t.Fatal("pending round advanced integration commit", before, after, err)
	}
	if raw, err := os.ReadFile(filepath.Join(r.Directory, "b")); err != nil || string(raw) != "b\n" {
		t.Fatal("pending round applied integration source", string(raw), err)
	}
}

func TestDevelopmentCIRoundConflictInspectionDoesNotOwnImplementation(t *testing.T) {
	t.Parallel()
	ctx := integrationTestContext(t)
	r, f, request := integrationRuntime(t)
	pending := false
	request = integrationCIRound(t, r, request, &pending)
	ownIntegrationFile(t, r, "a", "owned local change\n")
	integrationPush(t, f, "a", "external conflicting change\n")
	_, err := r.ReconcileExternal(ctx, "semantic", request)
	var conflict *gitstate.IntegrationConflictError
	if !errors.As(err, &conflict) {
		t.Fatal("fixture did not enter actual conflict-proposal admission", err)
	}
	child := request
	child.ID += "/implementation"
	if err = r.requireCIRound(ctx, child); err != nil {
		t.Fatal("conflict controller consumed implementation ownership", err)
	}
}
