package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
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
	x.f.iterationOptions = developmentIterationOptions([]any{value.Map{"instructions": "Apply the follow-up repair.", "role": "implementation"}}, []any{})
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
