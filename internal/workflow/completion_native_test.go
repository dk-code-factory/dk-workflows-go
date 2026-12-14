package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestCompletionSDKRecoveryDeliversOriginalAssignmentAndCapturedFileNames(t *testing.T) {
	for _, instructionOnly := range []bool{true, false} {
		t.Run(map[bool]string{true: "instruction-only", false: "custom skill instructions"}[instructionOnly], func(t *testing.T) {
			f := newNativeContinuationFixture(t)
			if _, err := tasks.Git(context.Background(), f.directory, "init"); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(f.directory, "src", "original.go")
			if err := storage.Atomic(source, []byte("original source")); err != nil {
				t.Fatal(err)
			}
			store, err := tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", f.directory)
			if err != nil {
				t.Fatal(err)
			}
			primaryCalls, checkCalls := 0, 0
			makeEngine := func() *Engine {
				worker := f.worker()
				worker.Tools = func(r Request) ([]agents.Tool, error) { return ScopedRepositoryTools(f.directory, false, r) }
				worker.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
					payload, err := value.Object([]byte(native.Prompt[strings.IndexByte(native.Prompt, '{'):]))
					if err != nil {
						t.Fatal(err)
					}
					inputs := value.Obj(payload["inputs"])
					if inputs["completion_only"] != true {
						primaryCalls++
						return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"summary":"primary deliberately omitted a deliverable"}`}, nil
					}
					checkCalls++
					original := value.Obj(value.Obj(inputs["primary_assignment"])["request"])
					invocation := value.Obj(original["invocation"])
					if invocation["instructions"] != "Assess the selected parser and explicitly provide the omitted compatibility table" || original["role"] != "verifier" || value.Obj(original["inputs"])["required_input"] != "original selected requirement" {
						t.Fatal("fresh SDK check lost original semantic assignment", inputs)
					}
					if instructionOnly && invocation["skill"] != "" || !instructionOnly && invocation["skill"] != "dk-workflows:dk-commit-message" {
						t.Fatal("original skill assignment changed", invocation)
					}
					// A transient new name must be denied even if it disappears before the
					// post-check capture. Checking freshness afterward cannot undo a read.
					novel := filepath.Join(f.directory, "src", "new.go")
					if err := storage.Atomic(novel, []byte("unadmitted source")); err != nil {
						t.Fatal(err)
					}
					checked := false
					for _, tool := range native.Agent.Tools {
						if tool.Name != "read_file" {
							continue
						}
						checked = true
						if _, err := tool.Execute(ctx, json.RawMessage(`{"path":"src/new.go"}`)); err == nil {
							t.Fatal("completion read a newly created name absent from capture")
						}
						if _, err := tool.Execute(ctx, json.RawMessage(`{"path":"src/original.go"}`)); err != nil {
							t.Fatal("completion lost admitted source", err)
						}
					}
					if !checked {
						t.Fatal("completion source broker missing")
					}
					if err := os.Remove(novel); err != nil {
						t.Fatal(err)
					}
					return agents.Response{Text: completionFixtureJSON(`{"complete":true,"findings":[],"evidence":["src/original.go"],"summary":"verified omitted table obligation"}`)}, nil
				})
				definition := LeafDefinition{Store: store, Config: f.loader, Repository: "github.com/o/r", Directory: f.directory, ReadOnly: true, Execution: func(r Request) (value.Map, error) {
					return worker.ExecutionIdentity(r, "offline-completion-runtime"), nil
				}}
				managed := &ManagedWorker{Worker: worker, Store: store, Spec: definition.Spec, Start: tasks.StartOptions{Run: f.id, Cycle: f.id}}
				return &Engine{Config: f.loader, Lifecycle: f.control, Worker: managed}
			}
			paths, inputs := []string{"src"}, []string{"required_input"}
			request := Request{ID: f.id, Role: "verifier", Invocation: config.Invocation{Instructions: "Assess the selected parser and explicitly provide the omitted compatibility table", Options: value.Map{}, Required: true}, Inputs: value.Map{"required_input": "original selected requirement"}, Binding: &StageBinding{Paths: &paths, Inputs: &inputs}}
			if !instructionOnly {
				request.Invocation.Skill = "dk-workflows:dk-commit-message"
			}
			run := func(ctx context.Context) (Outcome, error) {
				engine := makeEngine()
				if instructionOnly {
					return engine.Worker.Execute(ctx, request)
				}
				return engine.Execute(ctx, request)
			}
			out, firstErr := run(context.Background())
			if out.Complete || primaryCalls != 1 || checkCalls != 0 {
				t.Fatal("missing primary checklist bypassed admission", out, firstErr, primaryCalls, checkCalls)
			}
			f.control, err = tasks.OpenWorkflow(f.loc, f.id, "")
			if err != nil {
				t.Fatal(err)
			}
			store = &tasks.Store{Root: store.Root, Subject: store.Subject}
			if !instructionOnly {
				if err = f.control.Resume(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			out, err = run(tasks.WithContinuation(context.Background(), tasks.Continuation{}))
			if err != nil || !out.Complete || primaryCalls != 1 || checkCalls != 1 {
				t.Fatal("completion-only SDK recovery failed or repeated primary", out, err, primaryCalls, checkCalls)
			}
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			for key, raw := range value.Obj(manifest["entries"]) {
				state := value.Obj(value.Obj(raw)["go_completion"])
				refs := value.List(state["checks"])
				if len(refs) != 1 {
					t.Fatal("missing original check artifact")
				}
				artifact, err := storage.Read(filepath.Join(store.Root, "results", value.String(value.Obj(refs[0])["file"])))
				if err != nil {
					t.Fatal(err)
				}
				nativeRef := value.Obj(artifact["native_result"])
				assignment := tasks.CompletionAssignment(key, value.String(artifact["round"]))
				receipt, err := tasks.ValidateNativeReceipt(context.Background(), f.loc, assignment, nativeRef)
				if err != nil || value.Obj(receipt["cost"])["taskId"] != receipt["taskId"] {
					t.Fatal("completion did not retain authoritative SDK evidence", receipt, err)
				}
			}
		})
	}
}

func TestCompletionSDKHistoricalRecoveryRetainsOriginalInputsAndScope(t *testing.T) {
	f := newNativeContinuationFixture(t)
	if _, err := tasks.Git(context.Background(), f.directory, "init"); err != nil {
		t.Fatal(err)
	}
	if err := storage.Atomic(filepath.Join(f.directory, "src", "original.go"), []byte("original historical source")); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", f.directory)
	if err != nil {
		t.Fatal(err)
	}
	calls, checks := 0, 0
	makeWorker := func() *ManagedWorker {
		sdk := f.worker()
		sdk.Tools = func(r Request) ([]agents.Tool, error) { return ScopedRepositoryTools(f.directory, false, r) }
		sdk.Backend = leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
			payload, err := value.Object([]byte(r.Prompt[strings.IndexByte(r.Prompt, '{'):]))
			if err != nil {
				t.Fatal(err)
			}
			inputs := value.Obj(payload["inputs"])
			if inputs["completion_only"] != true {
				calls++
				return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"summary":"historical primary"}`}, nil
			}
			checks++
			original := value.Obj(value.Obj(inputs["primary_assignment"])["request"])
			if inputs["historical_completion_only"] != true || value.Obj(original["inputs"])["head"] != "original-head" || value.Obj(original["invocation"])["instructions"] != "Verify the original historical compatibility table" {
				t.Fatal("historical check substituted current assignment", inputs)
			}
			for _, tool := range r.Agent.Tools {
				if tool.Name == "read_file" {
					if _, err := tool.Execute(ctx, json.RawMessage(`{"path":"src/new.go"}`)); err == nil {
						t.Fatal("historical completion read name outside its original capture")
					}
					if _, err := tool.Execute(ctx, json.RawMessage(`{"path":"src/original.go"}`)); err != nil {
						t.Fatal("historical completion lost original admitted name", err)
					}
				}
			}
			return agents.Response{Text: completionFixtureJSON(`{"complete":true,"findings":[],"evidence":["original immutable report"]}`)}, nil
		})
		definition := LeafDefinition{Store: store, Config: f.loader, Repository: "github.com/o/r", Directory: f.directory, ReadOnly: true, Execution: func(r Request) (value.Map, error) { return sdk.ExecutionIdentity(r, "offline-history-runtime"), nil }}
		return &ManagedWorker{Worker: sdk, Store: store, Spec: definition.Spec, Start: tasks.StartOptions{Run: f.id, Cycle: f.id}}
	}
	paths := []string{"src"}
	request := Request{ID: "phase", Role: "verifier", ReviewerPhase: "start", Invocation: config.Invocation{Instructions: "Verify the original historical compatibility table", Options: value.Map{}, Required: true}, Inputs: value.Map{"head": "original-head", "required_input": "original requirement"}, Binding: &StageBinding{Paths: &paths}}
	if out, err := makeWorker().Execute(context.Background(), request); err != nil || out.Complete || calls != 1 {
		t.Fatal(out, err, calls)
	}
	if err := storage.Atomic(filepath.Join(f.directory, "src", "new.go"), []byte("new current source")); err != nil {
		t.Fatal(err)
	}
	if err := storage.Atomic(filepath.Join(f.directory, "src", "original.go"), []byte("edited current source")); err != nil {
		t.Fatal(err)
	}
	request.Inputs["head"] = "current-head"
	store = &tasks.Store{Root: store.Root, Subject: store.Subject}
	out, err := makeWorker().Execute(context.Background(), request)
	if err != nil || !out.Complete || !out.Historical || calls != 1 || checks != 1 {
		t.Fatal("historical completion lost original obligation or repeated analysis", out, err, calls, checks)
	}
}
