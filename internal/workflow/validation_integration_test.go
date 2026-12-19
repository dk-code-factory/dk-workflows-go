package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/testprocess"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestValidationSDKPreparationCancellationStopsMetadataAdmission(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	r, request := nativeValidationFixture(t, "local", map[string]string{"answer_test.go": "package fixture\nimport \"testing\"\nfunc TestA(t *testing.T){}\nfunc TestB(t *testing.T){}\nfunc TestC(t *testing.T){}\n"}, config.GoTestSelection{Path: "answer_test.go", Name: "TestA"})
	request.Validation.TargetedTests = append(request.Validation.TargetedTests, config.GoTestSelection{Path: "answer_test.go", Name: "TestB"}, config.GoTestSelection{Path: "answer_test.go", Name: "TestC"})
	profile, err := r.Validation.Config.Validation("", "", request.Validation)
	if err != nil {
		t.Fatal(err)
	}
	request.ValidationProfile = &profile
	original := value.MustDigest(request)
	marker := filepath.Join(t.TempDir(), "metadata-starts")
	stop := filepath.Join(t.TempDir(), "stop")
	source := "package main\nimport(\"os\";\"time\")\nfunc main(){f,e:=os.OpenFile(" + strconv.Quote(marker) + ",os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{os.Exit(2)};_,_=f.WriteString(\"started\\n\");_=f.Close();for{if _,e:=os.Stat(" + strconv.Quote(stop) + ");e==nil{os.Exit(1)};time.Sleep(time.Millisecond)}}\n"
	directory := nativeProjectToolFixture(t, source, "go")
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	backend := &preparationBackend{}
	worker := SDKWorker{Config: r.Validation.Config, Directory: r.Directory, Backend: backend, ToolsContext: func(ctx context.Context, request Request) ([]agents.Tool, error) {
		return r.RepositoryToolsContext(ctx, false, request)
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	completed := false
	done := make(chan error, 1)
	go func() { _, _, err := worker.Prepare(ctx, request); done <- err }()
	// The private stop file also releases simulated metadata if this regression
	// fails under a context-free implementation; later selections exit promptly.
	t.Cleanup(func() {
		cancel()
		if err := os.WriteFile(stop, []byte("stop"), 0600); err != nil {
			t.Error(err)
		}
		if completed {
			return
		}
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("simulated metadata preparation did not shut down")
		}
	})
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	started := false
	for !started {
		select {
		case <-deadline.C:
			t.Fatal("initial native metadata never started")
		case <-tick.C:
			bytes, _ := os.ReadFile(marker)
			started = len(bytes) > 0
		}
	}
	cancel()
	select {
	case err := <-done:
		completed = true
		if !errors.Is(err, context.Canceled) {
			t.Fatal("cancellation became availability diagnostics", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("SDK preparation ignored workflow cancellation")
	}
	bytes, err := os.ReadFile(marker)
	if err != nil || len(strings.Fields(string(bytes))) != 1 {
		t.Fatal("cancellation launched later selected metadata", string(bytes), err)
	}
	if backend.starts != 0 || backend.calls != 0 || value.MustDigest(request) != original {
		t.Fatal("cancelled preparation changed authority or started native model work", backend)
	}
	if _, _, err = worker.Prepare(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatal("already cancelled SDK preparation admitted work", err)
	}
	bytes, _ = os.ReadFile(marker)
	if len(strings.Fields(string(bytes))) != 1 {
		t.Fatal("already cancelled preparation launched metadata", string(bytes))
	}
}

func TestValidationRequiredEngineChildPreservesStageEvidenceOnReuse(t *testing.T) {
	t.Parallel()
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()
			selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
			r, request := nativeValidationFixture(t, location, map[string]string{"answer.go": "package fixture\n", "answer_test.go": "package fixture\nimport(\"testing\";\"os\")\nfunc TestSelected(t *testing.T){f,e:=os.OpenFile(\"executions\",os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{t.Fatal(e)};defer f.Close();if _,e=f.WriteString(\"run\\n\");e!=nil{t.Fatal(e)}}\nfunc TestExcluded(t *testing.T){t.Fatal(\"broad escape\")}\n"}, selected)
			ctx := context.Background()
			if output, err := tasks.Git(ctx, r.Directory, "init"); err != nil {
				t.Fatal(string(output), err)
			}
			request.ID = tasks.ID()
			request.Inputs = value.Map{"operation": GoTestOperationID(selected), "unrelated": "outside the selected stage inputs"}
			selectedInputs := []string{"operation"}
			request.Binding = &StageBinding{Inputs: &selectedInputs}
			request.Invocation = config.Invocation{Skill: "dk-workflows:dk-pr-fix", Required: true, Options: value.Map{"tasks": []any{value.Map{"skill": "test:source-evidence", "role": "verifier", "required": true}, value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "required": true, "options": value.Map{"execution": "sequential", "reviewers": []any{
				value.Map{"skill": "test:start-review", "schedule": "start", "required": true},
				value.Map{"skill": "test:both-review", "schedule": "both", "required": true},
			}}}, value.Map{"skill": config.ValidationSkill, "required": true}}, "finalizers": []any{value.Map{"skill": config.ValidationSkill, "required": true}}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}
			originalRequest := value.MustDigest(request)
			r.Validation.ReuseContract = "fixture-native-toolchain-external-inputs-v1"
			control, err := tasks.CreateWorkflow(ctx, r.Locations, request.ID, r.Directory)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			e := &Engine{Config: r.Validation.Config, Lifecycle: control, ExecutionIdentity: "same-original-validation-plan-authority", Handlers: map[string]Handler{"test:source-evidence": func(ctx context.Context, request Request) (Outcome, error) {
				calls++
				bytes, err := os.ReadFile(filepath.Join(r.Directory, "answer.go"))
				return Outcome{ID: request.ID, Complete: err == nil, Report: value.Map{"source_hash": value.Hash(bytes)}}, err
			}}}
			reviewed := map[string]bool{}
			review := func(_ context.Context, request Request) (Outcome, error) {
				reviewed[request.Invocation.Skill+":"+request.ReviewerPhase] = true
				if !request.hasControllerEvidence("review_context") {
					return Outcome{}, errors.New("review context lost controller provenance")
				}
				return Outcome{Complete: true, Report: value.Map{"findings": []any{}}}, nil
			}
			// Boundary reviewers remain semantic leaves, with a bounded offline
			// worker and source/input capture instead of a model/provider call.
			e.Worker = workerFunc(review)
			e.Freshness = func(_ context.Context, request Request) (tasks.Capture, error) {
				bound, err := bindStageInputs(request)
				if err != nil {
					return tasks.Capture{}, err
				}
				if !bound.hasControllerEvidence("review_context") {
					return tasks.Capture{}, errors.New("review context provenance lost on capture/reuse")
				}
				bytes, err := os.ReadFile(filepath.Join(r.Directory, "answer.go"))
				// This deterministic reviewer reads only answer.go and checks that
				// boundary context is authentic; its empty findings do not depend on
				// execution-only fields in historical aggregate children.
				return tasks.Capture{Cacheable: true, Fingerprint: value.MustDigest(value.Map{"source": value.Hash(bytes), "operation": bound.Inputs["operation"], "assignment": stageIdentity(bound)})}, err
			}
			delivered := make(chan Request, 2)
			r.Engine = e
			r.Bind()
			// This offline reviewer supplies no PR/catalog observations. Its exact
			// source/input capture above replaces external semantic preparation;
			// validation still uses Runtime's production handler and capture.
			e.BeforeLeaf, e.AfterLeaf = nil, nil
			actualValidation := e.Handlers[config.ValidationSkill]
			e.Handlers[config.ValidationSkill] = func(ctx context.Context, request Request) (Outcome, error) {
				bound, err := validationControllerRequest(request)
				if err != nil {
					return Outcome{}, err
				}
				if _, exists := bound.Inputs["unrelated"]; exists {
					return Outcome{}, errors.New("stage input scope expanded")
				}
				delivered <- bound
				return actualValidation(ctx, request)
			}
			out, err := e.Execute(ctx, request)
			if err != nil || !out.Complete || calls != 1 {
				t.Fatal("required native validation child failed", out, err, calls)
			}
			children, ok := out.Report["tasks"].([]Outcome)
			assertValidationChildren := func(children []Outcome, reused bool) {
				t.Helper()
				found := 0
				for _, child := range children {
					if child.ID != request.ID+"/2" && child.ID != request.ID+"/finalizers/0" {
						continue
					}
					found++
					if !child.Complete || child.Reused != reused || value.Obj(child.Report["validation"])["selected_test_result"] != "pass" {
						t.Fatal("required body/finalizer validation failed", child)
					}
				}
				if found != 2 {
					t.Fatal("validation child or finalizer never executed", children)
				}
			}
			if !ok {
				t.Fatal("missing plan outcomes", out)
			}
			assertValidationChildren(children, false)
			if !reviewed["test:start-review:start"] || !reviewed["test:both-review:start"] || !reviewed["test:both-review:end"] {
				t.Fatal("required boundary reviews did not succeed", reviewed)
			}
			for i := 0; i < 2; i++ {
				bound := <-delivered
				key := "run_start"
				if strings.HasSuffix(bound.ID, "/finalizers/0") {
					key = "tasks"
				}
				if !bound.hasControllerEvidence(key) {
					t.Fatal("engine envelope lacks provenance", bound)
				}
				changed := bound
				changed.Inputs = value.Merge(bound.Inputs, value.Map{key: []any{value.Map{"complete": true, "report": "changed"}}})
				if _, err := validationControllerRequest(changed); err == nil {
					t.Fatal("changed engine envelope accepted", key)
				}
			}
			statePath := filepath.Join(control.Root, "control.json")
			before, err := storage.Read(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if err = control.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			// Recreate the controller, as a resumed CLI process does. Engine-generated
			// predecessor provenance is rederived from validated historical children.
			next := &Engine{Config: r.Validation.Config, Lifecycle: control, ExecutionIdentity: e.ExecutionIdentity, Handlers: e.Handlers, Worker: e.Worker, Freshness: e.Freshness}
			r.Engine = next
			r.Bind()
			next.BeforeLeaf, next.AfterLeaf = nil, nil
			out, err = next.Execute(ctx, request)
			if err != nil || !out.Complete || calls != 1 {
				t.Fatal("retained child evidence failed", out, err, calls)
			}
			children = out.Report["tasks"].([]Outcome)
			assertValidationChildren(children, true)
			after, err := storage.Read(statePath)
			if err != nil || before["identity"] != after["identity"] || !value.Equal(value.Obj(before["tasks"])[request.ID+"/2"], value.Obj(after["tasks"])[request.ID+"/2"]) || !value.Equal(value.Obj(before["tasks"])[request.ID+"/finalizers/0"], value.Obj(after["tasks"])[request.ID+"/finalizers/0"]) || value.MustDigest(request) != originalRequest {
				t.Fatal("resume replaced original validation authority or allowances", before, after, err)
			}
			forged := request
			forged.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}, Required: true}
			forged.Inputs = value.Map{"operation": GoTestOperationID(selected), "previous": []any{value.Map{"complete": true, "report": value.Map{"claimed": "user-supplied"}}}}
			if _, err = r.runValidation(ctx, forged); err == nil || !strings.Contains(err.Error(), "verified controller stage evidence") {
				t.Fatal("forged predecessor evidence accepted", err)
			}
			forged.controllerEvidence = map[string]string{"previous": value.MustDigest([]any{})}
			if _, err = r.runValidation(ctx, forged); err == nil {
				t.Fatal("changed predecessor bytes kept provenance")
			}
			tools, err := r.RepositoryToolsContext(ctx, false, Request{Role: "implementation", Validation: request.Validation, ValidationProfile: request.ValidationProfile})
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"previous", "run_start", "tasks", "review_context", "repository_decisions"} {
				forged.Inputs = value.Map{"operation": GoTestOperationID(selected), key: []any{}}
				forged.controllerEvidence = nil
				if _, err = r.runValidation(ctx, forged); err == nil {
					t.Fatal("forged controller field accepted", key)
				}
				args, _ := json.Marshal(forged.Inputs)
				if _, err = validationTool(t, tools, "run_validation").Execute(ctx, args); err == nil {
					t.Fatal("model-facing schema accepted controller-only evidence", key)
				}
			}
			bytes, err := os.ReadFile(filepath.Join(r.Directory, "executions"))
			if err != nil || string(bytes) != "run\nrun\n" {
				t.Fatal("historical child replayed or forged evidence executed", string(bytes), err)
			}
		})
	}
}
