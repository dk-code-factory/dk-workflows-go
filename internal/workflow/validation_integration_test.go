package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestValidationSDKPreparationCancellationStopsMetadataAdmission(t *testing.T) {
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
	directory := t.TempDir()
	script := "#!/bin/sh\nprintf 'started\\n' >> '" + strings.ReplaceAll(marker, "'", "'\"'\"'") + "'\nwhile [ ! -f '" + strings.ReplaceAll(stop, "'", "'\"'\"'") + "' ]; do :; done\nexit 1\n"
	if err = os.WriteFile(filepath.Join(directory, "go"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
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
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
			r, request := nativeValidationFixture(t, location, map[string]string{"answer.go": "package fixture\n", "answer_test.go": "package fixture\nimport(\"testing\";\"os\")\nfunc TestSelected(t *testing.T){f,e:=os.OpenFile(\"executions\",os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{t.Fatal(e)};defer f.Close();if _,e=f.WriteString(\"run\\n\");e!=nil{t.Fatal(e)}}\nfunc TestExcluded(t *testing.T){t.Fatal(\"broad escape\")}\n"}, selected)
			ctx := context.Background()
			if output, err := tasks.Git(ctx, r.Directory, "init"); err != nil {
				t.Fatal(string(output), err)
			}
			request.ID = tasks.ID()
			request.Inputs = value.Map{"operation": GoTestOperationID(selected)}
			request.Invocation = config.Invocation{Skill: "dk-workflows:dk-pr-fix", Required: true, Options: value.Map{"tasks": []any{value.Map{"skill": "test:source-evidence", "role": "verifier", "required": true}, value.Map{"skill": config.ValidationSkill, "required": true}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}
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
			r.Engine = e
			r.Bind()
			out, err := e.Execute(ctx, request)
			if err != nil || !out.Complete || calls != 1 {
				t.Fatal("required native validation child failed", out, err, calls)
			}
			children, ok := out.Report["tasks"].([]Outcome)
			if !ok || len(children) != 2 || !children[1].Complete || value.Obj(children[1].Report["validation"])["selected_test_result"] != "pass" {
				t.Fatal("validation child never executed", out)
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
			next := &Engine{Config: r.Validation.Config, Lifecycle: control, ExecutionIdentity: e.ExecutionIdentity, Handlers: e.Handlers}
			r.Engine = next
			r.Bind()
			out, err = next.Execute(ctx, request)
			if err != nil || !out.Complete || calls != 1 {
				t.Fatal("retained child evidence failed", out, err, calls)
			}
			children = out.Report["tasks"].([]Outcome)
			if len(children) != 2 || !children[1].Reused {
				t.Fatal("unchanged validation child did not reuse original evidence", out)
			}
			after, err := storage.Read(statePath)
			if err != nil || before["identity"] != after["identity"] || !value.Equal(value.Obj(before["tasks"])[request.ID+"/1"], value.Obj(after["tasks"])[request.ID+"/1"]) || value.MustDigest(request) != originalRequest {
				t.Fatal("resume replaced original validation authority or allowances", before, after, err)
			}
			forged := request
			forged.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}, Required: true}
			forged.Inputs = value.Map{"operation": GoTestOperationID(selected), "previous": []any{value.Map{"complete": true, "report": value.Map{"claimed": "user-supplied"}}}}
			if _, err = r.runValidation(ctx, forged); err == nil || !strings.Contains(err.Error(), "verified controller stage evidence") {
				t.Fatal("forged predecessor evidence accepted", err)
			}
			forged.previousEvidence = value.MustDigest([]any{})
			if _, err = r.runValidation(ctx, forged); err == nil {
				t.Fatal("changed predecessor bytes kept provenance")
			}
			tools, err := r.RepositoryToolsContext(ctx, false, Request{Role: "implementation", Validation: request.Validation, ValidationProfile: request.ValidationProfile})
			if err != nil {
				t.Fatal(err)
			}
			args, _ := json.Marshal(value.Map{"operation": GoTestOperationID(selected), "previous": []any{}})
			if _, err = validationTool(t, tools, "run_validation").Execute(ctx, args); err == nil {
				t.Fatal("model-facing schema accepted controller-only evidence")
			}
			bytes, err := os.ReadFile(filepath.Join(r.Directory, "executions"))
			if err != nil || string(bytes) != "run\n" {
				t.Fatal("historical child replayed or forged evidence executed", string(bytes), err)
			}
		})
	}
}
