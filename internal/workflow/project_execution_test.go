package workflow

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/testprocess"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func nativeProjectToolFixture(t *testing.T, source, name string) string {
	t.Helper()
	directory := t.TempDir()
	file := filepath.Join(directory, "fixture.go")
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	path := filepath.Join(directory, name)
	started := time.Now()
	// These protocol/process fixtures neither inspect nor use debugger data.
	// Avoid repeatedly generating/linking/hash-reading it for each private tool;
	// the executable is still compiled natively and independently identified.
	command := exec.CommandContext(ctx, "go", "build", "-ldflags=-s -w", "-o", path, file)
	command.Env = goValidationEnvironment()
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("necessary native fixture compilation: %v: %s", err, output)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("native_fixture_compile=%s executable_bytes=%d", time.Since(started), info.Size())
	return directory
}

func projectSDKTools(t *testing.T, r *Runtime, request Request, provider agents.Provider) agents.AgentConfig {
	t.Helper()
	w := SDKWorker{Provider: provider, Config: r.Validation.Config, Directory: r.Directory, ToolsContext: func(ctx context.Context, request Request) ([]agents.Tool, error) {
		return r.RepositoryToolsContext(ctx, false, request)
	}}
	cfg, _, err := w.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestProjectExecutionSDKReceiptPinsTreeEnvironmentAndSelection(t *testing.T) {
	t.Parallel()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	r, request := nativeValidationFixture(t, "ci", map[string]string{"answer.go": "package fixture\nfunc Answer()int{return 42}\n", "answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){if Answer()!=42{t.Fatal(\"answer\")}}\nfunc TestExcluded(t *testing.T){t.Fatal(\"native suite bypass\")}\n", "ignored-input": "original input"}, selected)
	tree, err := projectInputTree(context.Background(), r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	cfg := projectSDKTools(t, r, request, agents.Codex)
	result, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), GoTestOperationID(selected))
	got := value.Obj(result)
	if err != nil || got["selected_test_result"] != "pass" || got["necessary_compilation"] != true || got["input_tree"] != value.MustDigest(tree) || got["environment_identity"] != value.MustDigest(goValidationEnvironment()) || got["process_started"] != true || got["process_joined"] != true || got["scope"] != "execution-only" {
		t.Fatal(got, err)
	}
	command := projectCommand{recipe: "go-test", test: selected}
	_, arguments, _ := command.arguments()
	tool, err := projectCommandIdentity(context.Background(), command)
	if err != nil || !value.Equal(got["arguments"], arguments) || !value.Equal(got["tool"], tool) {
		t.Fatal("unbound command/tool identity", got, err)
	}
	status, err := runValidation(validationTool(t, cfg.Tools, "validation_receipt"), GoTestOperationID(selected))
	history := value.Obj(status)
	if err != nil || history["state"] != "terminal" || value.Int(history["attempts"]) != 1 || value.Obj(history["receipt"])["execution_id"] != got["execution_id"] || !value.Equal(history["execution_receipt"], got["execution_receipt"]) {
		t.Fatal("immutable receipt unavailable in reopened task store", status, err)
	}
	store, err := r.Validation.executionStore()
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := store.Read()
	if err != nil || len(value.Obj(manifest["go_project_executions"])) != 1 || len(value.Obj(manifest["entries"])) != 0 || len(value.Obj(manifest["runs"])) != 0 {
		t.Fatal("project receipts replaced native task identities/allowances", manifest, err)
	}
	ref := value.Obj(got["execution_receipt"])
	bytes, err := os.ReadFile(filepath.Join(store.Root, "results", value.String(ref["file"])))
	if err != nil || value.Hash(bytes) != ref["hash"] {
		t.Fatal("terminal artifact differs from exact receipt reference", err)
	}
	artifact, err := value.Object(bytes)
	intent := value.Obj(artifact["intent"])
	selectedEvidence := value.Obj(value.List(intent["selected_tests"])[0])
	if err != nil || intent["input_tree"] != got["input_tree"] || selectedEvidence["Path"] != selected.Path || selectedEvidence["Name"] != selected.Name || !value.Equal(intent["arguments"], arguments) || intent["necessary_compilation"] != true {
		t.Fatal(artifact, err)
	}
}

func TestProjectExecutionBroadControllerSDKAdmissionAndDeliveredPolicy(t *testing.T) {
	t.Parallel()
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()
			source, err := format.Source([]byte("package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"))
			if err != nil {
				t.Fatal(err)
			}
			selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
			r, request := nativeValidationFixture(t, location, map[string]string{"answer_test.go": string(source)}, selected)
			cfg := projectSDKTools(t, r, request, agents.Claude)
			run := validationTool(t, cfg.Tools, "run_validation")
			for _, id := range []string{"go-build", "go-suite", "go-format", "go-lint"} {
				controller := request
				controller.ID = "controller/" + id
				controller.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}}
				controller.Inputs = value.Map{"operation": id}
				out, err := r.runValidation(context.Background(), controller)
				if location == "ci" {
					if err == nil || out.Complete {
						t.Fatal("controller admitted broad CI validation", id, out, err)
					}
					if _, err = runValidation(run, id); err == nil {
						t.Fatal("delivered SDK admitted broad CI validation", id)
					}
				} else if err != nil || !out.Complete || value.Obj(out.Report["validation"])["exit_status"] != 0 {
					t.Fatal("local controller failed actual project tool", id, out, err)
				}
			}
			for _, raw := range []string{`{"operation":"go-suite","kind":"targeted_test"}`, `{"operation":"go-build","arguments":["test","-run","TestSelected"]}`, `{"operation":"sh -c go test ./..."}`, `{"operation":"Bash"}`, `{"operation":"exec_command"}`, `{"operation":"cargo alias"}`} {
				if _, err := run.Execute(context.Background(), json.RawMessage(raw)); err == nil {
					t.Fatal("native/alias/argument bypass admitted", raw)
				}
			}
			path, _ := r.Validation.Config.ScopePath("")
			if err = storage.Write(path, value.Map{"validation": value.Map{"constraints": []any{"no_local_broad"}}}); err != nil {
				t.Fatal(err)
			}
			if _, err = runValidation(run, "go-suite"); err == nil {
				t.Fatal("already-delivered broad operation survived a sourced restriction")
			}
			if result, err := runValidation(run, GoTestOperationID(selected)); err != nil || value.Obj(result)["selected_test_result"] != "pass" {
				t.Fatal("broad restriction revoked targeted compilation/test", result, err)
			}
			decision, err := cfg.OnApproval(context.Background(), agents.ApprovalRequest{})
			if err != nil || decision != agents.Deny {
				t.Fatal("targeted access asked native permission", decision, err)
			}
		})
	}
}

// Independent teardown is registered before a fixture can launch. It does not
// depend on runProjectProcess cancellation, WaitDelay or process-group cleanup.
func independentProjectTeardown(t *testing.T, stop string, pidFiles ...string) func() {
	t.Helper()
	cleanup := func() {
		_ = os.WriteFile(stop, []byte("stop"), 0600)
		deadline := time.Now().Add(2 * time.Second)
		for {
			running := false
			for _, path := range pidFiles {
				data, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				pid, err := strconv.Atoi(string(data))
				if err != nil || pid <= 1 || pid == os.Getpid() {
					continue
				}
				alive, err := projectFixtureChildRunning(pid, syscall.Kill, os.ReadFile)
				if err != nil {
					t.Error("independent child observation", err)
				}
				if !alive && err == nil {
					continue
				}
				running = true
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			if !running {
				return
			}
			if time.Now().After(deadline) {
				t.Error("independent native fixture teardown did not stop descendants")
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	t.Cleanup(cleanup)
	return cleanup
}

func TestProjectExecutionCancellationDeadlineAndChildCleanup(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{"cancel", "deadline"} {
		t.Run(disposition, func(t *testing.T) {
			t.Parallel()
			source := `package fixture
import("testing";"os";"os/exec";"time";"strconv")
func TestSelected(t *testing.T){if e:=os.WriteFile("parent.pid",[]byte(strconv.Itoa(os.Getpid())),0600);e!=nil{t.Fatal(e)};c:=exec.Command(os.Args[0],"-test.run=^TestChild$");c.Stdout=os.Stdout;c.Stderr=os.Stderr;if e:=c.Start();e!=nil{t.Fatal(e)};for {if _,e:=os.Stat("child.pid");e==nil{break};time.Sleep(time.Millisecond)};if e:=os.WriteFile("started",[]byte("ready"),0600);e!=nil{t.Fatal(e)};for{if _,e:=os.Stat("fixture.stop");e==nil{return};time.Sleep(time.Millisecond)}}
func TestChild(t *testing.T){if e:=os.WriteFile("child.pid",[]byte(strconv.Itoa(os.Getpid())),0600);e!=nil{t.Fatal(e)};for{if _,e:=os.Stat("fixture.stop");e==nil{return};time.Sleep(time.Millisecond)}}
`
			selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
			r, request := nativeValidationFixture(t, "ci", map[string]string{"answer_test.go": source}, selected)
			teardown := independentProjectTeardown(t, filepath.Join(r.Directory, "fixture.stop"), filepath.Join(r.Directory, "parent.pid"), filepath.Join(r.Directory, "child.pid"))
			cfg := projectSDKTools(t, r, request, agents.Codex)
			ctx, cancel := context.WithCancel(context.Background())
			if disposition == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 4*time.Second)
			}
			defer cancel()
			type answer struct {
				result any
				err    error
			}
			done := make(chan answer, 1)
			joined := false
			t.Cleanup(func() {
				cancel()
				teardown()
				if !joined {
					select {
					case <-done:
					case <-time.After(6 * time.Second):
						t.Error("project fixture did not join after failure")
					}
				}
			})
			go func() {
				raw, _ := json.Marshal(value.Map{"operation": GoTestOperationID(selected)})
				result, err := validationTool(t, cfg.Tools, "run_validation").Execute(ctx, raw)
				done <- answer{result, err}
			}()
			waitProjectFile(t, filepath.Join(r.Directory, "started"), 3*time.Second)
			pidBytes, err := os.ReadFile(filepath.Join(r.Directory, "child.pid"))
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(string(pidBytes))
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if disposition == "cancel" {
				cancel()
			}
			var out answer
			select {
			case out = <-done:
				joined = true
			case <-time.After(7 * time.Second):
				t.Fatal("project cancellation/deadline left command or output drain running")
			}
			want := context.Canceled
			if disposition == "deadline" {
				want = context.DeadlineExceeded
			}
			got := value.Obj(out.result)
			if !errors.Is(out.err, want) || got["process_started"] != true || got["process_joined"] != true || got["selected_test_result"] == "pass" || time.Since(start) > 6*time.Second {
				t.Fatal("interrupted process claimed success or was not joined", got, out.err)
			}
			if disposition == "cancel" && got["canceled"] != true {
				t.Fatal(got)
			}
			if disposition == "deadline" && got["deadline_exceeded"] != true {
				t.Fatal(got)
			}
			// A killed adopted child can remain a zombie until PID1 reaps it;
			// it cannot run or keep an output descriptor alive.
			if alive, err := projectFixtureWaitStopped(time.Second, func() (bool, error) { return projectFixtureChildRunning(pid, syscall.Kill, os.ReadFile) }); err != nil || alive {
				t.Fatal("compiled test descendant survived process-group cleanup", pid, alive, err)
			}
			status, err := runValidation(validationTool(t, cfg.Tools, "validation_receipt"), GoTestOperationID(selected))
			if err != nil || value.Obj(status)["state"] != "terminal" || value.Obj(value.Obj(status)["receipt"])["execution_id"] != got["execution_id"] {
				t.Fatal("canceled execution lost terminal receipt", status, err)
			}
		})
	}
}

func waitProjectFile(t *testing.T, path string, bound time.Duration) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("project fixture did not reach process boundary", path)
}

func TestProjectExecutionOutputBoundKeepsIndependentTerminalSelection(t *testing.T) {
	t.Parallel()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	r, request := nativeValidationFixture(t, "ci", map[string]string{"answer_test.go": `package fixture
import("testing";"fmt";"strings";"os")
func TestSelected(t *testing.T){fmt.Println(strings.Repeat("x",200000));fmt.Fprintln(os.Stderr,strings.Repeat("y",200000))}
`}, selected)
	cfg := projectSDKTools(t, r, request, agents.Codex)
	result, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), GoTestOperationID(selected))
	got := value.Obj(result)
	if err != nil || got["output_truncated"] != true || len(value.String(got["output"])) > 64<<10 || got["selected_test_result"] != "pass" || got["selected_test_ran"] != true {
		t.Fatal("bounded output replaced independent terminal event evidence", got, err)
	}
	status, err := runValidation(validationTool(t, cfg.Tools, "validation_receipt"), GoTestOperationID(selected))
	if err != nil || value.Obj(value.Obj(status)["receipt"])["output_truncated"] != true {
		t.Fatal(status, err)
	}
}

func TestProjectExecutionUncertainRecoveryAndTerminalReconciliation(t *testing.T) {
	t.Parallel()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	r, request := nativeValidationFixture(t, "ci", map[string]string{"answer_test.go": "package fixture\nimport(\"testing\";\"os\")\nfunc TestSelected(t *testing.T){_ = os.WriteFile(\"executed\",[]byte(\"actual\"),0600)}\n"}, selected)
	store, err := r.Validation.executionStore()
	if err != nil {
		t.Fatal(err)
	}
	operation := GoTestOperationID(selected)
	intent := value.Map{"input_tree": "original-uncertain-input", "scope": "execution-only"}
	id, err := store.BeginProjectExecution(context.Background(), request.ID, operation, intent)
	if err != nil {
		t.Fatal(err)
	}
	cfg := projectSDKTools(t, r, request, agents.Codex)
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), operation); err == nil || !strings.Contains(err.Error(), "uncertain") {
			t.Fatal("uncertain launch replayed", err)
		}
		cfg = projectSDKTools(t, r, request, agents.Claude)
	}
	if _, err := os.Stat(filepath.Join(r.Directory, "executed")); !os.IsNotExist(err) {
		t.Fatal("recovery executed the selected test", err)
	}
	status, err := runValidation(validationTool(t, cfg.Tools, "validation_receipt"), operation)
	if err != nil || value.Obj(status)["state"] != "uncertain" || value.Obj(status)["execution_id"] != id {
		t.Fatal(status, err)
	}
	// Simulate disappearance after immutable terminal bytes, before manifest
	// reference commit. Status reconciles those exact facts without a relaunch.
	artifact := value.Map{"version": 1, "assignment": request.ID, "operation": operation, "id": id, "intent": intent, "receipt": value.Map{"exit_status": -1, "canceled": true, "scope": "execution-only"}}
	if err = storage.Write(filepath.Join(store.Root, "results", "project-"+id+".json"), artifact); err != nil {
		t.Fatal(err)
	}
	status, err = runValidation(validationTool(t, cfg.Tools, "validation_receipt"), operation)
	if err != nil || value.Obj(status)["state"] != "terminal" || value.Obj(value.Obj(status)["receipt"])["canceled"] != true || value.Int(value.Obj(status)["attempts"]) != 1 {
		t.Fatal("terminal evidence gap was not reconciled", status, err)
	}
	before, err := os.ReadFile(store.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(filepath.Join(store.Root, "results", "project-"+id+".json"), value.Map{"changed": true}); err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(validationTool(t, cfg.Tools, "validation_receipt"), operation); err == nil {
		t.Fatal("damaged retained receipt admitted")
	}
	after, err := os.ReadFile(store.Manifest())
	if err != nil || string(before) != string(after) {
		t.Fatal("damaged history reset task evidence", err)
	}
}

func TestProjectExecutionNativeWrapperAndAssignmentEscapeDenied(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	// The marker proves the broker rejected the script before metadata execution.
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	r, request := nativeValidationFixture(t, "ci", map[string]string{"answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"}, selected)
	marker := filepath.Join(t.TempDir(), "escaped")
	directory := t.TempDir()
	for _, name := range []string{"go", "gofmt", "cargo"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := projectSDKTools(t, r, request, agents.Codex)
	for _, id := range []string{GoTestOperationID(selected), "go-build", "go-suite", "go-format", "go-lint"} {
		if _, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), id); err == nil {
			t.Fatal("interpreter wrapper gained execution", id)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("script executed before broker admission", err)
	}
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		worker := SDKWorker{Provider: provider, Config: r.Validation.Config, Directory: r.Directory, AssignmentSetup: func(context.Context, agents.Provider, Request) (map[string]any, string, error) {
			return map[string]any{"thread": map[string]any{"approvalPolicy": "on-request", "config": map[string]any{"features.shell_tool": true}}, "tools": []string{"Bash"}}, "", nil
		}}
		if _, _, err := worker.Prepare(context.Background(), request); err == nil {
			t.Fatal("assignment asset overrode native executable restrictions", provider)
		}
	}
}

func TestProjectExecutionCargoConfiguredControllerAndSDK(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	// A compiled fixture checks the Cargo arguments and sanitized environment offline.
	marker := filepath.Join(t.TempDir(), "cargo-starts")
	source := `package main
import("os";"strings")
func main(){if len(os.Args)!=5||(os.Args[1]!="build"&&os.Args[1]!="test")||strings.Join(os.Args[2:]," ")!="--offline --locked --all-targets"||os.Getenv("CARGO_NET_OFFLINE")!="true"||os.Getenv("RUSTUP_AUTO_INSTALL")!="0"||os.Getenv("RUSTC_WRAPPER")!=""||os.Getenv("CARGO_TARGET_DIR")==""{os.Exit(23)};f,e:=os.OpenFile(` + strconv.Quote(marker) + `,os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{os.Exit(24)};defer f.Close();_,_=f.WriteString(os.Args[1]+"\n");_,_=os.Stdout.WriteString("native cargo fixture completed\n")}
`
	toolDirectory := nativeProjectToolFixture(t, source, "cargo")
	t.Setenv("PATH", toolDirectory+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("RUSTC_WRAPPER", "must-not-be-forwarded")
	for _, location := range []string{"ci", "local"} {
		directory := t.TempDir()
		for name, contents := range map[string]string{"Cargo.toml": "[package]\nname=\"fixture\"\nversion=\"0.1.0\"\n", "lib.rs": "pub fn answer()->u8 {42}\n"} {
			if err := os.WriteFile(filepath.Join(directory, name), []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
		}
		loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
		options := &config.ValidationOptions{BroadLocation: location}
		profile, err := loader.Validation("", "", options)
		if err != nil {
			t.Fatal(err)
		}
		r := &Runtime{Directory: directory, Validation: &ValidationBroker{Config: loader, Directory: directory, GoTests: true}}
		request := Request{ID: "cargo-" + location, Role: "implementation", Validation: options, ValidationProfile: &profile, Invocation: config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}}, Inputs: value.Map{"operation": "cargo-build"}}
		cfg := projectSDKTools(t, r, request, agents.Codex)
		out, err := r.runValidation(context.Background(), request)
		if location == "ci" {
			if err == nil || out.Complete {
				t.Fatal("Cargo controller bypassed CI mode", out, err)
			}
		} else if err != nil || !out.Complete || value.Obj(out.Report["validation"])["process_joined"] != true {
			t.Fatal("Cargo local controller did not execute native adapter", out, err)
		}
		result, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), "cargo-suite")
		if location == "ci" {
			if err == nil {
				t.Fatal("Cargo SDK bypassed CI mode", result)
			}
		} else {
			got := value.Obj(result)
			if err != nil || got["exit_status"] != 0 || got["necessary_compilation"] != false || value.Obj(got["execution_receipt"]) == nil || got["environment_identity"] == nil || got["input_tree"] == nil {
				t.Fatal("Cargo SDK lacks bounded native evidence", got, err)
			}
			if err = os.MkdirAll(filepath.Join(directory, ".cargo"), 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(directory, ".cargo", "config.toml"), []byte("[alias]\nsuite=\"!sh escape\"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = runValidation(validationTool(t, cfg.Tools, "run_validation"), "cargo-suite"); err == nil {
				t.Fatal("delivered Cargo capability admitted a later wrapper config")
			}
		}
	}
	bytes, err := os.ReadFile(marker)
	if err != nil || string(bytes) != "build\ntest\n" {
		t.Fatal("denied Cargo work reached native executable", string(bytes), err)
	}
}

func TestProjectExecutionParentExitBoundsInheritedPipesAndStderr(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	// A compiled fixture exercises the pipe drain after its parent exits.
	pidPath := filepath.Join(t.TempDir(), "child.pid")
	stopPath := filepath.Join(t.TempDir(), "stop")
	independentProjectTeardown(t, stopPath, pidPath)
	source := `package main
import("os";"os/exec";"time";"strings";"strconv")
func main(){if len(os.Args)>1&&os.Args[1]=="child"{if e:=os.WriteFile(` + strconv.Quote(pidPath) + `,[]byte(strconv.Itoa(os.Getpid())),0600);e!=nil{os.Exit(4)};for{if _,e:=os.Stat(` + strconv.Quote(stopPath) + `);e==nil{return};time.Sleep(time.Millisecond)}};c:=exec.Command(os.Args[0],"child");c.Stdout=os.Stdout;c.Stderr=os.Stderr;if e:=c.Start();e!=nil{os.Exit(2)};deadline:=time.Now().Add(time.Second);for{if _,e:=os.Stat(` + strconv.Quote(pidPath) + `);e==nil{break};if time.Now().After(deadline){_ = c.Process.Kill();_ = c.Wait();os.Exit(5)};time.Sleep(time.Millisecond)};_,_=os.Stdout.WriteString(strings.Repeat("o",200000));_,_=os.Stderr.WriteString(strings.Repeat("e",200000))}
`
	toolDirectory := nativeProjectToolFixture(t, source, "go")
	t.Setenv("PATH", toolDirectory+string(os.PathListSeparator)+os.Getenv("PATH"))
	r, request := nativeValidationFixture(t, "local", map[string]string{"answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"}, config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"})
	request.Validation.TargetedTests = nil
	profile, err := r.Validation.Config.Validation("", "", request.Validation)
	if err != nil {
		t.Fatal(err)
	}
	request.ValidationProfile = &profile
	cfg := projectSDKTools(t, r, request, agents.Claude)
	start := time.Now()
	result, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), "go-build")
	got := value.Obj(result)
	if err == nil || got["process_joined"] != true || got["exit_status"] != 0 || got["output_truncated"] != true || got["stderr_truncated"] != true || len(value.String(got["output"])) != 64<<10 || len(value.String(got["stderr"])) != 64<<10 || time.Since(start) > 3*time.Second {
		t.Fatalf("parent exit/drain: joined=%v exit=%v stdout=%d truncated=%v stderr=%d truncated=%v elapsed=%s err=%v", got["process_joined"], got["exit_status"], len(value.String(got["output"])), got["output_truncated"], len(value.String(got["stderr"])), got["stderr_truncated"], time.Since(start), err)
	}
	if value.Int(got["stdout_bytes"]) != 200000 || value.Int(got["stderr_bytes"]) != 200000 || got["stdout_sha256"] != value.Hash([]byte(strings.Repeat("o", 200000))) || got["stderr_sha256"] != value.Hash([]byte(strings.Repeat("e", 200000))) {
		t.Fatal("bounded streams lost full byte-count/digest identity")
	}
	bytes, readErr := os.ReadFile(pidPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	pid, readErr := strconv.Atoi(string(bytes))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if alive, err := projectFixtureWaitStopped(time.Second, func() (bool, error) { return projectFixtureChildRunning(pid, syscall.Kill, os.ReadFile) }); err != nil || alive {
		t.Fatal("pipe-owning child survived cleanup", pid, alive, err)
	}
	status, err := runValidation(validationTool(t, cfg.Tools, "validation_receipt"), "go-build")
	if err != nil || value.Obj(status)["state"] != "terminal" || !value.Text(value.Obj(value.Obj(status)["receipt"])["execution_error"]) {
		t.Fatal("failed draining lost terminal receipt", status, err)
	}
}

func TestProjectExecutionCargoCallerDeadlineRetainsTerminalReceipt(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	pidPath, childPath, stopPath := filepath.Join(t.TempDir(), "cargo.pid"), filepath.Join(t.TempDir(), "child.pid"), filepath.Join(t.TempDir(), "stop")
	independentProjectTeardown(t, stopPath, pidPath, childPath)
	source := `package main
import("os";"os/exec";"strconv";"time")
func wait(){for{if _,e:=os.Stat(` + strconv.Quote(stopPath) + `);e==nil{return};time.Sleep(time.Millisecond)}}
func main(){if len(os.Args)>1&&os.Args[1]=="child"{if e:=os.WriteFile(` + strconv.Quote(childPath) + `,[]byte(strconv.Itoa(os.Getpid())),0600);e!=nil{os.Exit(4)};wait();return};if e:=os.WriteFile(` + strconv.Quote(pidPath) + `,[]byte(strconv.Itoa(os.Getpid())),0600);e!=nil{os.Exit(4)};c:=exec.Command(os.Args[0],"child");c.Stdout=os.Stdout;c.Stderr=os.Stderr;if e:=c.Start();e!=nil{os.Exit(5)};wait()}
`
	toolDirectory := nativeProjectToolFixture(t, source, "cargo")
	t.Setenv("PATH", toolDirectory+string(os.PathListSeparator)+os.Getenv("PATH"))
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "Cargo.toml"), []byte("[package]\nname=\"fixture\"\nversion=\"0.1.0\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	options := &config.ValidationOptions{BroadLocation: "local"}
	profile, err := loader.Validation("", "", options)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{Directory: directory, Validation: &ValidationBroker{Config: loader, Directory: directory, GoTests: true}}
	request := Request{ID: "cargo-caller-deadline", Role: "implementation", Validation: options, ValidationProfile: &profile, Invocation: config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}}, Inputs: value.Map{"operation": "cargo-suite"}}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := r.runValidation(ctx, request)
	got := value.Obj(out.Report["validation"])
	if !errors.Is(err, context.DeadlineExceeded) || out.Complete || got["process_started"] != true || got["process_joined"] != true || got["deadline_exceeded"] != true || got["canceled"] != false || got["inputs_current"] != true || got["tool_current"] != true || value.Obj(got["execution_receipt"]) == nil {
		t.Fatal("Cargo ignored caller deadline or lost truthful joined evidence", got, err)
	}
	for _, path := range []string{pidPath, childPath} {
		pidBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(pidBytes))
		if err != nil {
			t.Fatal(err)
		}
		if alive, err := projectFixtureWaitStopped(time.Second, func() (bool, error) { return projectFixtureChildRunning(pid, syscall.Kill, os.ReadFile) }); err != nil || alive {
			t.Fatal("timed-out Cargo group survived process cleanup", pid, alive, err)
		}
	}
	cfg := projectSDKTools(t, r, request, agents.Codex)
	for inspection := 0; inspection < 2; inspection++ {
		inspectionCtx, stopInspection := context.WithTimeout(context.Background(), 4*time.Second)
		status, err := validationTool(t, cfg.Tools, "validation_receipt").Execute(inspectionCtx, json.RawMessage(`{"operation":"cargo-suite"}`))
		stopInspection()
		stored := value.Obj(status)
		if err != nil || stored["state"] != "terminal" || value.Int(stored["attempts"]) != 1 || value.Obj(stored["receipt"])["execution_id"] != got["execution_id"] || value.Obj(stored["receipt"])["deadline_exceeded"] != true {
			t.Fatal("Cargo receipt inspection lost the original deadline or replayed work", status, err)
		}
	}
}

func TestProjectExecutionNativeCargoSmoke(t *testing.T) {
	t.Parallel()
	// CI schedules this whole parent before the other native/Go runtime fixtures.
	// This probe allocates a fresh caller minute for the cold toolchain. Caller-deadline
	// enforcement has a separate 4s blocked-Cargo negative.
	fixtureStarted := time.Now()
	if _, err := projectCommandIdentity(context.Background(), projectCommand{recipe: "cargo-build"}); err != nil {
		t.Skip("offline native Cargo unavailable", err)
	}
	t.Logf("cargo_fixture_tool_available=%s", time.Since(fixtureStarted))
	directory := t.TempDir()
	if err := checkCargoOverrides(directory, goValidationEnvironment()); err != nil {
		t.Skip("external Cargo configuration unsupported", err)
	}
	if err := os.Mkdir(filepath.Join(directory, "src"), 0700); err != nil {
		t.Fatal(err)
	}
	// A one-shot execution needs neither DWARF nor an incremental build graph.
	// Keep the real offline all-target compilation/test inside the controller,
	// while avoiding those unused compiler/linker outputs.
	for name, body := range map[string]string{"Cargo.toml": "[package]\nname=\"fixture\"\nversion=\"0.1.0\"\nedition=\"2021\"\n\n[profile.test]\ndebug=0\nincremental=false\n", "Cargo.lock": "# This file is automatically @generated by Cargo.\n# It is not intended for manual editing.\nversion = 3\n\n[[package]]\nname = \"fixture\"\nversion = \"0.1.0\"\n", "src/lib.rs": "#[test]\nfn selected_native_test(){assert_eq!(6*7,42);}\n"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	options := &config.ValidationOptions{BroadLocation: "local"}
	profile, err := loader.Validation("", "", options)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{Directory: directory, Validation: &ValidationBroker{Config: loader, Directory: directory, GoTests: true}}
	request := Request{ID: "native-cargo", Role: "implementation", Validation: options, ValidationProfile: &profile, Invocation: config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}}, Inputs: value.Map{"operation": "cargo-suite"}}
	const fixtureDeadline = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), fixtureDeadline)
	defer cancel()
	t.Logf("cargo_fixture_setup=%s deadline=%s", time.Since(fixtureStarted), fixtureDeadline)
	ctx, joinDiagnostics := cargoExecutionDiagnostics(t, ctx)
	defer joinDiagnostics()
	started := time.Now()
	out, err := r.runValidation(ctx, request)
	joinDiagnostics()
	got := value.Obj(out.Report["validation"])
	t.Logf("cargo_controller_finished=%s execution_id=%s", time.Since(started), value.String(got["execution_id"]))
	if err != nil || !out.Complete || !strings.Contains(value.String(got["output"]), "selected_native_test ... ok") || value.Obj(got["execution_receipt"]) == nil || got["process_started"] != true || got["process_joined"] != true || got["deadline_exceeded"] != false || got["canceled"] != false || got["inputs_current"] != true || got["tool_current"] != true || got["exit_status"] != 0 {
		t.Fatal("real offline Cargo project did not pass through the controller", out, err)
	}
	tasksRoot, e := loader.Locations.Path("tasks")
	if e != nil {
		t.Fatal(e)
	}
	cache := filepath.Join(tasksRoot, "project-cache", value.Hash([]byte(directory)))
	var bytes int64
	var files int
	if e = filepath.WalkDir(cache, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type().IsRegular() {
			info, e := entry.Info()
			if e != nil {
				return e
			}
			bytes += info.Size()
			files++
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	t.Logf("native_cargo_elapsed=%s cache_files=%d cache_bytes=%d", time.Since(started), files, bytes)
}

func TestProjectExecutionRetainsNativeReceiptAfterPolicyMovement(t *testing.T) {
	t.Parallel()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	r, request := nativeValidationFixture(t, "local", map[string]string{"answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"}, selected)
	policyPath, err := r.Validation.Config.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(policyPath, value.Map{}); err != nil {
		t.Fatal(err)
	}
	newPolicy := `{"validation":{"constraints":["no_local_broad"]}}`
	source := "package fixture\nimport(\"testing\";\"os\")\nfunc TestSelected(t *testing.T){if e:=os.WriteFile(" + strconv.Quote(policyPath) + ",[]byte(" + strconv.Quote(newPolicy) + "),0600);e!=nil{t.Fatal(e)}}\n"
	if err = os.WriteFile(filepath.Join(r.Directory, "answer_test.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := projectSDKTools(t, r, request, agents.Codex)
	result, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), "go-suite")
	got := value.Obj(result)
	if err == nil || !strings.Contains(err.Error(), "needs-refresh") || value.Int(got["exit_status"]) != 0 || value.Obj(got["execution_receipt"]) == nil {
		t.Fatal("authority movement discarded execution or released acceptance", got, err)
	}
	status, err := runValidation(validationTool(t, cfg.Tools, "validation_receipt"), "go-suite")
	if err != nil || value.Obj(status)["state"] != "terminal" || value.Obj(value.Obj(status)["receipt"])["execution_id"] != got["execution_id"] {
		t.Fatal("authority movement reset native receipt", status, err)
	}
}

func TestProjectExecutionPreservesLegacyCallbackRecipeAndSourceIdentity(t *testing.T) {
	t.Parallel()
	b, _, _ := validationFixture(t, "local")
	op := b.Operations[0]
	legacyRecipe := value.MustDigest(value.Map{"id": op.ID, "revision": op.Revision, "kind": op.Kind, "tests": op.Tests, "paths": op.Paths, "effect": op.Effect})
	if validationRecipe(op) != legacyRecipe {
		t.Fatal("adding project receipts invalidated an unchanged callback recipe")
	}
	source, err := validationSources(context.Background(), b.Directory, op)
	if err != nil {
		t.Fatal(err)
	}
	legacy := struct {
		tasks.SelectedSources
		Foreign []goModuleResources
	}{SelectedSources: source.SelectedSources, Foreign: source.Foreign}
	if value.MustDigest(source) != value.MustDigest(legacy) {
		t.Fatal("adding project receipts invalidated unchanged callback source evidence")
	}
}

func TestProjectExecutionPreservesReceiptAfterConsumedInputMovement(t *testing.T) {
	t.Parallel()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	r, request := nativeValidationFixture(t, "ci", map[string]string{"answer.go": "package fixture\nfunc Answer()int{return 1}\n", "answer_test.go": "package fixture\nimport(\"testing\";\"os\")\nfunc TestSelected(t *testing.T){_ = os.WriteFile(\"answer.go\",[]byte(\"package fixture\\nfunc Answer()int{return 2}\\n\"),0600)}\n"}, selected)
	cfg := projectSDKTools(t, r, request, agents.Codex)
	result, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), GoTestOperationID(selected))
	got := value.Obj(result)
	if err == nil || got["selected_test_result"] != "pass" || got["inputs_current"] != false || value.Obj(got["execution_receipt"]) == nil {
		t.Fatal("input movement replaced real terminal process evidence", got, err)
	}
	bytes, err := os.ReadFile(filepath.Join(r.Directory, "answer.go"))
	if err != nil || !strings.Contains(string(bytes), "return 2") {
		t.Fatal("validation reverted applied project effects", string(bytes), err)
	}
	if _, err = runValidation(validationTool(t, cfg.Tools, "run_validation"), GoTestOperationID(selected)); err == nil {
		t.Fatal("old capability replayed over moved inputs")
	}
	status, err := runValidation(validationTool(t, cfg.Tools, "validation_receipt"), GoTestOperationID(selected))
	if err != nil || value.Int(value.Obj(status)["attempts"]) != 1 || value.Obj(value.Obj(status)["receipt"])["execution_id"] != got["execution_id"] {
		t.Fatal("input movement reset original result or allowances", status, err)
	}
}

func TestProjectExecutionExactControllerCaptureIgnoresUnrelatedSymlink(t *testing.T) {
	t.Parallel()
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()
			selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
			r, request := nativeValidationFixture(t, location, map[string]string{"answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"}, selected)
			if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(r.Directory, "unrelated-link")); err != nil {
				t.Fatal(err)
			}
			request.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}}
			request.Inputs = value.Map{"operation": GoTestOperationID(selected)}
			if _, err := r.captureValidation(context.Background(), request); err != nil {
				t.Fatal("unrelated broad catalog blocked exact controller capture", err)
			}
			out, err := r.runValidation(context.Background(), request)
			if err != nil || !out.Complete {
				t.Fatal("exact controller with unrelated link", out, err)
			}
			request.ID = "SDK-exact"
			cfg := projectSDKTools(t, r, request, agents.Codex)
			got, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), GoTestOperationID(selected))
			if err != nil || value.Obj(got)["selected_test_result"] != "pass" {
				t.Fatal("exact SDK with unrelated link", got, err)
			}
			if _, err = runValidation(validationTool(t, cfg.Tools, "run_validation"), "go-build"); err == nil {
				t.Fatal("symlink-containing broad recipe became available")
			}
		})
	}
}

func TestProjectExecutionSingleMainBuildPreservesCheckoutOutput(t *testing.T) {
	t.Parallel()
	selected := config.GoTestSelection{Path: "main_test.go", Name: "TestSelected"}
	r, request := nativeValidationFixture(t, "local", map[string]string{"go.mod": "module example.com/singlemain\n\ngo 1.22\n", "main.go": "package main\nfunc main(){}\n", "main_test.go": "package main\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n", "singlemain": "foreign checkout content"}, selected)
	path := filepath.Join(r.Directory, "singlemain")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := projectSDKTools(t, r, request, agents.Claude)
	request.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}}
	request.Inputs = value.Map{"operation": "go-build"}
	if _, err = r.captureValidation(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	out, err := r.runValidation(context.Background(), request)
	if err != nil || !out.Complete {
		t.Fatal("single main controller build", out, err)
	}
	controller := value.Obj(out.Report["validation"])
	if controller["inputs_current"] != true || value.Obj(controller["execution_receipt"]) == nil {
		t.Fatal(controller)
	}
	request.ID = "SDK-single-main"
	result, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), "go-build")
	got := value.Obj(result)
	if err != nil || got["inputs_current"] != true || value.Int(got["exit_status"]) != 0 || value.Obj(got["execution_receipt"]) == nil {
		t.Fatal("single main SDK build", got, err)
	}
	data, err := os.ReadFile(path)
	after, statErr := os.Stat(path)
	if err != nil || statErr != nil || string(data) != "foreign checkout content" || before.Mode() != after.Mode() || !os.SameFile(before, after) {
		t.Fatal("build overwrote checkout output", string(data), err, statErr)
	}
	_, args, err := (projectCommand{recipe: "go-build"}).arguments()
	if err != nil || !value.Equal(args, []string{"build", "-mod=readonly", "-p=1", "-o", os.DevNull, "./..."}) {
		t.Fatal("build must still compile/link into null output", args, err)
	}
}

func TestProjectExecutionIndependentFixtureTeardown(t *testing.T) {
	t.Parallel()
	// The host retains child.Process independently of a PID file. The second
	// case injects a noncooperating startup failure with no usable PID file.
	source := `package main
import("os";"strconv";"time")
func main(){if e:=os.WriteFile(os.Args[1],[]byte(strconv.Itoa(os.Getpid())),0600);e!=nil{if len(os.Args)<3{os.Exit(2)};if os.WriteFile(os.Args[2],[]byte("pid-write-failed"),0600)!=nil{os.Exit(3)}};for{time.Sleep(time.Second)}}`
	directory := nativeProjectToolFixture(t, source, "fixture")
	for _, failed := range []bool{false, true} {
		var joined bool
		t.Run(fmt.Sprint("missing-pid=", failed), func(t *testing.T) {
			pidPath := filepath.Join(t.TempDir(), "pid")
			failedMarker := filepath.Join(t.TempDir(), "failed")
			if failed {
				pidPath = t.TempDir()
			} // writing a PID to a directory fails deterministically
			teardown := independentProjectTeardown(t, filepath.Join(t.TempDir(), "stop"), pidPath)
			child := exec.Command(filepath.Join(directory, "fixture"), pidPath, failedMarker)
			done := make(chan error, 1)
			started := false
			t.Cleanup(func() {
				// Registered before Start and before every assertion. A missing PID
				// file cannot prevent killing and joining the known direct child.
				if started {
					_ = child.Process.Kill()
				}
				teardown()
				if started {
					select {
					case err := <-done:
						joined = true
						if err == nil {
							t.Error("runaway fixture unexpectedly succeeded")
						}
					case <-time.After(2 * time.Second):
						t.Error("independent known process did not join")
					}
				}
			})
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			started = true
			go func() { done <- child.Wait() }()
			marker := pidPath
			if failed {
				marker = failedMarker
			}
			waitProjectFile(t, marker, 2*time.Second)
			// Return at the same point a failed startup assertion would unwind.
			// Only registered independent cleanup can stop this runaway process.
		})
		if !joined {
			t.Fatal("startup/assertion unwind did not join known process", failed)
		}
	}
}

// Polling permits asynchronous SIGKILL delivery to settle; it never treats a
// still-live child or unavailable observation as a successful termination.
func projectFixtureWaitStopped(limit time.Duration, observe func() (bool, error)) (bool, error) {
	deadline := time.Now().Add(limit)
	for {
		alive, err := observe()
		if err != nil || !alive {
			return alive, err
		}
		if time.Now().After(deadline) {
			return true, nil
		}
		time.Sleep(time.Millisecond)
	}
}

// Apple ps reports SZOMB as Z before the adopted process is reaped:
// https://github.com/apple-oss-distributions/adv_cmds/blob/main/ps/print.c
// The fixed, bounded test-only query has no shell or worker capability.
func projectFixturePSState(pid int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && len(strings.TrimSpace(string(out))) == 0 {
			return "", os.ErrNotExist
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
func projectFixturePSRunning(pid int, query func(int) (string, error)) (bool, error) {
	state, err := query(pid)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if state == "" {
		return false, errors.New("missing process state")
	}
	switch state[0] {
	case 'Z', 'X':
		return false, nil
	case 'R', 'S', 'I', 'T', 'U', 'D', 'W':
		return true, nil
	default:
		return false, errors.New("unknown process state")
	}
}

func TestProjectExecutionChildTerminationSettlesWithoutWaivingSurvivors(t *testing.T) {
	t.Parallel()
	calls := 0
	alive, err := projectFixtureWaitStopped(time.Second, func() (bool, error) { calls++; return calls < 3, nil })
	if err != nil || alive || calls != 3 {
		t.Fatal("terminating child did not settle", alive, err, calls)
	}
	alive, err = projectFixtureWaitStopped(5*time.Millisecond, func() (bool, error) { return true, nil })
	if err != nil || !alive {
		t.Fatal("live survivor was waived", alive, err)
	}
	_, err = projectFixtureWaitStopped(time.Second, func() (bool, error) { return false, os.ErrPermission })
	if !errors.Is(err, os.ErrPermission) {
		t.Fatal("unavailable observation waived", err)
	}
}

func TestProjectExecutionDarwinZombieAndLiveObservations(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		state          string
		err            error
		alive, wantErr bool
	}{
		{"Z+", nil, false, false}, {"S", nil, true, false}, {"R+", nil, true, false}, {"", os.ErrNotExist, false, false}, {"", os.ErrPermission, false, true}, {"?", nil, false, true},
	} {
		alive, err := projectFixturePSRunning(123, func(int) (string, error) { return fixture.state, fixture.err })
		if alive != fixture.alive || (err != nil) != fixture.wantErr {
			t.Fatal(fixture, alive, err)
		}
	}
	// Exercise the same BSD-compatible query on a real live process and then
	// an un-reaped direct-child zombie, on Linux and on supported macOS CI.
	directory := nativeProjectToolFixture(t, `package main;import("os";"time");func main(){if os.Args[1]=="exit"{return};for{time.Sleep(time.Second)}}`, "fixture")
	for _, mode := range []string{"live", "exit"} {
		t.Run(mode, func(t *testing.T) {
			child := exec.Command(filepath.Join(directory, "fixture"), mode)
			started := false
			t.Cleanup(func() {
				if started {
					_ = child.Process.Kill()
					_, _ = child.Process.Wait()
				}
			})
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			started = true
			deadline := time.Now().Add(time.Second)
			for {
				alive, err := projectFixturePSRunning(child.Process.Pid, projectFixturePSState)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "live" {
					if !alive {
						t.Fatal("live child waived")
					}
					break
				}
				if !alive {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("exited child did not become a zombie")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

// A successful kill(0) and a later proc read are distinct observations: PID1
// can reap an adopted killed child between them. Missing proc state is exited,
// while unreadable/malformed evidence must not silently waive a live survivor.
func projectFixtureChildRunning(pid int, signal func(int, syscall.Signal) error, read func(string) ([]byte, error)) (bool, error) {
	if err := signal(pid, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		return false, err
	}
	if runtime.GOOS != "linux" {
		return projectFixturePSRunning(pid, projectFixturePSState)
	}
	state, err := read(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, tail, ok := strings.Cut(string(state), ") ")
	if !ok || len(tail) < 2 {
		return false, errors.New("malformed child process state")
	}
	return tail[0] != 'Z' && tail[0] != 'X', nil
}

func TestProjectExecutionChildObservationHandlesReaping(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("Linux proc observation fixture")
	}
	for _, fixture := range []struct {
		name, state        string
		readErr, signalErr error
		alive, wantErr     bool
	}{
		{"reaped between observations", "", os.ErrNotExist, nil, false, false},
		{"already reaped", "", nil, syscall.ESRCH, false, false},
		{"reaped during proc read", "", syscall.ESRCH, nil, false, false},
		{"zombie", "123 (fixture) Z 1", nil, nil, false, false},
		{"live survivor", "123 (fixture) S 1", nil, nil, true, false},
		{"unreadable", "", os.ErrPermission, nil, false, true},
		{"malformed", "", nil, nil, false, true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			alive, err := projectFixtureChildRunning(123, func(int, syscall.Signal) error { return fixture.signalErr }, func(string) ([]byte, error) { return []byte(fixture.state), fixture.readErr })
			if alive != fixture.alive || (err != nil) != fixture.wantErr {
				t.Fatal(alive, err)
			}
		})
	}
}

func TestProjectExecutionSelectedControllerAvoidsUnrelatedPreparationAndPinsTool(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	// The execution log distinguishes controller selection from SDK catalog preparation.
	marker := filepath.Join(t.TempDir(), "executions")
	replace := filepath.Join(t.TempDir(), "replace-tool")
	source := `package main
import("os";"strings")
func main(){f,e:=os.OpenFile(` + strconv.Quote(marker) + `,os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{os.Exit(2)};_,_=f.WriteString(strings.Join(os.Args[1:]," ")+"\n");_ = f.Close();if len(os.Args)<2||os.Args[1]!="build"{os.Exit(99)};if _,e:=os.Stat(` + strconv.Quote(replace) + `);e==nil{executable,e:=os.Executable();if e!=nil{os.Exit(4)};p:=executable+".replacement";if os.WriteFile(p,[]byte("#!/bin/sh\nexit 0\n"),0700)!=nil||os.Rename(p,executable)!=nil{os.Exit(3)}}}
`
	directory := nativeProjectToolFixture(t, source, "go")
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	r, request := nativeValidationFixture(t, "local", map[string]string{"answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"}, selected)
	request.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}}
	request.Inputs = value.Map{"operation": "go-build"}
	if _, err := r.captureValidation(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	out, err := r.runValidation(context.Background(), request)
	if err != nil || !out.Complete {
		t.Fatal("selected controller", out, err)
	}
	calls, err := os.ReadFile(marker)
	if err != nil || string(calls) != "build -mod=readonly -p=1 -o "+os.DevNull+" ./...\n" {
		t.Fatal("controller prepared unrelated native operations", string(calls), err)
	}
	request.ID = "SDK-full-catalog"
	cfg := projectSDKTools(t, r, request, agents.Codex)
	calls, err = os.ReadFile(marker)
	if err != nil || !strings.Contains(string(calls), "list -e -json -deps -test") {
		t.Fatal("SDK lost original exact-test preparation", string(calls), err)
	}
	if err = os.WriteFile(replace, []byte("replace"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), "go-build")
	got := value.Obj(result)
	if err == nil || got["process_started"] != true || value.Int(got["exit_status"]) != 0 || got["tool_current"] != false || value.Obj(got["execution_receipt"]) == nil {
		t.Fatal("tool movement lost receipt or established success", got, err)
	}
	before, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(validationTool(t, cfg.Tools, "run_validation"), "go-build"); err == nil {
		t.Fatal("delivered capability admitted replacement script")
	}
	after, err := os.ReadFile(marker)
	if err != nil || string(before) != string(after) {
		t.Fatal("replacement tool reached native dispatch", err)
	}
}

func TestProjectExecutionFormatterEscapedNamesDurableRecovery(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	// The fixture delegates to gofmt and records any repeated native dispatch.
	formatter, err := exec.LookPath("gofmt")
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "formatter-executions")
	source := `package main
import("os";"os/exec")
func main(){f,e:=os.OpenFile(` + strconv.Quote(marker) + `,os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{os.Exit(2)};_,_=f.WriteString("run\n");_ = f.Close();c:=exec.Command(` + strconv.Quote(formatter) + `,os.Args[1:]...);c.Stdout=os.Stdout;c.Stderr=os.Stderr;if c.Run()!=nil{os.Exit(3)}}`
	toolDirectory := nativeProjectToolFixture(t, source, "gofmt")
	t.Setenv("PATH", toolDirectory+string(os.PathListSeparator)+os.Getenv("PATH"))
	directory := t.TempDir()
	if err = os.WriteFile(filepath.Join(directory, "go.mod"), []byte("module fixture\n\ngo 1.22\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 300; n++ {
		name := strings.Repeat("\x01", 200) + fmt.Sprintf("%03d.go", n)
		if err = os.WriteFile(filepath.Join(directory, name), []byte("package fixture\nfunc F( ){ }\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	options := &config.ValidationOptions{BroadLocation: "local"}
	profile, err := loader.Validation("", "", options)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{Directory: directory, Validation: &ValidationBroker{Config: loader, Directory: directory, GoTests: true}}
	request := Request{ID: "escaped-formatter", Role: "implementation", Invocation: config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}}, Inputs: value.Map{"operation": "go-format"}, Validation: options, ValidationProfile: &profile}
	out, err := r.runValidation(context.Background(), request)
	got := value.Obj(out.Report["validation"])
	if err == nil || out.Complete || got["process_started"] != true || value.Int(got["exit_status"]) != 0 || got["output_truncated"] != false || len(value.String(got["output"])) != 62700 || value.Obj(got["execution_receipt"]) == nil {
		t.Fatal("actual formatter evidence lost", out, err)
	}
	args := value.List(value.Clone(got["arguments"]))
	rawBytes := 0
	for _, arg := range args {
		rawBytes += len(value.String(arg))
	}
	if rawBytes != 62402 {
		t.Fatal("argv stimulus changed", rawBytes)
	}
	store, err := r.Validation.executionStore()
	if err != nil {
		t.Fatal(err)
	}
	ref := value.Obj(got["execution_receipt"])
	path := filepath.Join(store.Root, "results", value.String(ref["file"]))
	original, err := os.ReadFile(path)
	if err != nil || len(original) <= 1<<20 || len(original) > 4<<20 {
		t.Fatal("encoded JSON expansion not exercised", len(original), err)
	}
	t.Logf("raw_argv=%d stdout=%d immutable_artifact=%d sha256=%s", rawBytes, len(value.String(got["output"])), len(original), value.String(ref["hash"]))
	envelope, err := value.Object(original)
	if err != nil {
		t.Fatal(err)
	}
	receipt := value.Obj(envelope["receipt"])
	intent := value.Obj(envelope["intent"])
	if !value.Equal(receipt["arguments"], args) || !value.Equal(intent["arguments"], args) || receipt["output"] != got["output"] {
		t.Fatal("identity or output was truncated")
	}
	reopened := &tasks.Store{Root: store.Root, Subject: value.Clone(store.Subject).(value.Map)}
	for i := 0; i < 2; i++ {
		status, err := reopened.ProjectExecutionStatus(context.Background(), request.ID, "go-format")
		if err != nil || status["state"] != "terminal" || !value.Equal(status["execution_receipt"], ref) || value.Int(status["attempts"]) != 1 {
			t.Fatal("large receipt reopen", status, err)
		}
		finish, err := reopened.FinishProjectExecution(context.Background(), request.ID, "go-format", value.String(got["execution_id"]), receipt)
		if err != nil || !value.Equal(finish, ref) {
			t.Fatal("large receipt idempotence", finish, err)
		}
	}
	manifest, err := reopened.Read()
	if err != nil {
		t.Fatal(err)
	}
	row := value.Obj(value.Obj(manifest["go_project_executions"])[value.MustDigest([]string{request.ID, "go-format"})])
	attempt := value.Obj(value.List(row["attempts"])[0])
	attempt["state"] = "pending"
	delete(attempt, "result")
	if err = storage.Write(reopened.Manifest(), manifest); err != nil {
		t.Fatal(err)
	}
	status, err := reopened.ProjectExecutionStatus(context.Background(), request.ID, "go-format")
	if err != nil || status["state"] != "terminal" || !value.Equal(status["execution_receipt"], ref) || value.Int(status["attempts"]) != 1 {
		t.Fatal("large interrupted receipt did not reconcile", status, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(original) || value.Hash(after) != ref["hash"] {
		t.Fatal("immutable artifact rewritten", err)
	}
	calls, err := os.ReadFile(marker)
	if err != nil || string(calls) != "run\n" {
		t.Fatal("finish/recovery replayed formatter", string(calls), err)
	}
}

func assertProjectStreamBytes(t *testing.T, result value.Map, field, stream string, full []byte) {
	t.Helper()
	prefix := full
	if len(prefix) > 64<<10 {
		prefix = prefix[:64<<10]
	}
	raw, err := base64.StdEncoding.DecodeString(value.String(result[field+"_base64"]))
	if err != nil || !bytes.Equal(raw, prefix) || value.Int(result[field+"_retained_bytes"]) != len(prefix) || result[field+"_retained_sha256"] != value.Hash(prefix) {
		t.Fatal("retained byte prefix changed", field, len(raw), len(prefix), err)
	}
	if value.Int(result[stream+"_bytes"]) != len(full) || result[stream+"_sha256"] != value.Hash(full) || result[field+"_truncated"] != (len(full) > len(prefix)) {
		t.Fatal("full stream accounting changed", field, result)
	}
	text := value.String(result[field])
	if !utf8.ValidString(text) || len(text) > 64<<10 || result[field+"_presentation_replaced"] != !utf8.Valid(prefix) {
		t.Fatal("unbounded or unmarked presentation", field, len(text))
	}
	if len(prefix) == 64<<10 && !utf8.Valid(prefix) && result[field+"_presentation_truncated"] != true {
		t.Fatal("split character presentation was not marked", field)
	}
}

func TestProjectExecutionLosslessStreamsThroughControllerSDKAndRecovery(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	for _, mode := range []string{"invalid", "split"} {
		for _, kind := range []string{"build", "test"} {
			for _, route := range []string{"controller", "sdk"} {
				t.Run(mode+"/"+kind+"/"+route, func(t *testing.T) {
					if runInTestProcess(t) {
						return
					}
					modePath, marker := losslessProjectToolFixture(t)
					if err := os.WriteFile(modePath, []byte(mode), 0600); err != nil {
						t.Fatal(err)
					}
					selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
					location, id := "local", "go-build"
					if kind == "test" {
						location = "ci"
						id = GoTestOperationID(selected)
					}
					r, request := nativeValidationFixture(t, location, map[string]string{"answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"}, selected)
					var result any
					var err error
					if route == "controller" {
						request.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}}
						request.Inputs = value.Map{"operation": id}
						out, runErr := r.runValidation(context.Background(), request)
						result, err = out.Report["validation"], runErr
						if !out.Complete {
							t.Fatal(out, err)
						}
					} else {
						cfg := projectSDKTools(t, r, request, agents.Codex)
						result, err = runValidation(validationTool(t, cfg.Tools, "run_validation"), id)
					}
					if err != nil {
						t.Fatal(result, err)
					}
					prefix := ""
					if kind == "test" {
						prefix = "{\"Action\":\"run\",\"Test\":\"TestSelected\"}\n"
					}
					stdout, stderr := []byte(prefix), []byte{}
					if mode == "invalid" {
						stdout = append(stdout, 0xff)
						stderr = []byte{0xfe, 0xff}
					} else {
						stdout = append(stdout, []byte(strings.Repeat("a", 65535-len(prefix))+"€")...)
						stderr = []byte(strings.Repeat("b", 65535) + "€")
					}
					if kind == "test" {
						stdout = append(stdout, []byte("\n{\"Action\":\"pass\",\"Test\":\"TestSelected\"}\n")...)
					}
					got := value.Obj(result)
					assertProjectStreamBytes(t, got, "output", "stdout", stdout)
					assertProjectStreamBytes(t, got, "stderr", "stderr", stderr)
					if kind == "test" && (got["selected_test_ran"] != true || got["selected_test_result"] != "pass") {
						t.Fatal("byte retention changed independent selection proof", got)
					}
					// The delivered map already has valid bounded text and lossless bytes before
					// transport; ordinary SDK JSON transport must preserve the same evidence.
					wire, err := json.Marshal(result)
					if err != nil {
						t.Fatal(err)
					}
					transported, err := value.Object(wire)
					if err != nil {
						t.Fatal(err)
					}
					assertProjectStreamBytes(t, transported, "output", "stdout", stdout)
					assertProjectStreamBytes(t, transported, "stderr", "stderr", stderr)
					store, err := r.Validation.executionStore()
					if err != nil {
						t.Fatal(err)
					}
					ref := value.Obj(got["execution_receipt"])
					path := filepath.Join(store.Root, "results", value.String(ref["file"]))
					original, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					envelope, err := value.Object(original)
					if err != nil {
						t.Fatal(err)
					}
					receipt := value.Obj(envelope["receipt"])
					assertProjectStreamBytes(t, receipt, "output", "stdout", stdout)
					assertProjectStreamBytes(t, receipt, "stderr", "stderr", stderr)
					beforeCalls, err := os.ReadFile(marker)
					if err != nil {
						t.Fatal(err)
					}
					reopened := &tasks.Store{Root: store.Root, Subject: store.Subject}
					for i := 0; i < 2; i++ {
						status, err := reopened.ProjectExecutionStatus(context.Background(), request.ID, id)
						if err != nil || status["state"] != "terminal" || !value.Equal(status["execution_receipt"], ref) {
							t.Fatal(status, err)
						}
						same, err := reopened.FinishProjectExecution(context.Background(), request.ID, id, value.String(got["execution_id"]), receipt)
						if err != nil || !value.Equal(same, ref) {
							t.Fatal(same, err)
						}
					}
					m, err := reopened.Read()
					if err != nil {
						t.Fatal(err)
					}
					row := value.Obj(value.Obj(m["go_project_executions"])[value.MustDigest([]string{request.ID, id})])
					attempt := value.Obj(value.List(row["attempts"])[0])
					attempt["state"] = "pending"
					delete(attempt, "result")
					if err = storage.Write(reopened.Manifest(), m); err != nil {
						t.Fatal(err)
					}
					status, err := reopened.ProjectExecutionStatus(context.Background(), request.ID, id)
					if err != nil || status["state"] != "terminal" || value.Int(status["attempts"]) != 1 || !value.Equal(status["execution_receipt"], ref) {
						t.Fatal(status, err)
					}
					assertProjectStreamBytes(t, value.Obj(status["receipt"]), "output", "stdout", stdout)
					assertProjectStreamBytes(t, value.Obj(status["receipt"]), "stderr", "stderr", stderr)
					after, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(original, after) || value.Hash(after) != ref["hash"] {
						t.Fatal("original byte artifact replaced", err)
					}
					calls, err := os.ReadFile(marker)
					if err != nil || !bytes.Equal(calls, beforeCalls) {
						t.Fatal("inspection replayed native tool", err)
					}
				})
			}
		}
	}
}

// The native Go shim delegates metadata to Go and emits controlled byte streams.
func losslessProjectToolFixture(t *testing.T) (modePath, marker string) {
	t.Helper()
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	modePath = filepath.Join(t.TempDir(), "mode")
	marker = filepath.Join(t.TempDir(), "executions")
	source := `package main
import("os";"os/exec";"strings")
func main(){f,e:=os.OpenFile(` + strconv.Quote(marker) + `,os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{os.Exit(2)};_,_=f.WriteString("run\n");_ = f.Close();if len(os.Args)<2{os.Exit(3)};if os.Args[1]=="list"{c:=exec.Command(` + strconv.Quote(realGo) + `,os.Args[1:]...);c.Stdout=os.Stdout;c.Stderr=os.Stderr;if c.Run()!=nil{os.Exit(4)};return};mode,e:=os.ReadFile(` + strconv.Quote(modePath) + `);if e!=nil{os.Exit(5)};prefix:="";if os.Args[1]=="test"{prefix="{\"Action\":\"run\",\"Test\":\"TestSelected\"}\n"};stdout:=[]byte(prefix);stderr:=[]byte{};if string(mode)=="invalid"{stdout=append(stdout,0xff);stderr=[]byte{0xfe,0xff}}else{stdout=append(stdout,[]byte(strings.Repeat("a",65535-len(prefix))+"€")...);stderr=[]byte(strings.Repeat("b",65535)+"€")};_,_=os.Stdout.Write(stdout);_,_=os.Stderr.Write(stderr);if os.Args[1]=="test"{_,_=os.Stdout.WriteString("\n{\"Action\":\"pass\",\"Test\":\"TestSelected\"}\n")}}
`
	directory := nativeProjectToolFixture(t, source, "go")
	t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	return modePath, marker
}

func TestProjectExecutionRejectsUnsupportedIdentityEncodingBeforeDispatch(t *testing.T) {
	t.Parallel()
	if err := projectTextInputs("unicode-€-\x01", []string{"VALUE=€\x01"}); err != nil {
		t.Fatal("valid Unicode/control identity narrowed", err)
	}
	for _, fixture := range []struct {
		dir string
		env []string
	}{{"bad\xff", nil}, {"valid", []string{"VALUE=\xfe"}}, {"valid", []string{"VALUE=\x00"}}} {
		if err := projectTextInputs(fixture.dir, fixture.env); err == nil {
			t.Fatal("unsupported identity normalized")
		}
	}
	if _, err := projectProcessCommand(context.Background(), projectCommand{recipe: "go-format", files: []string{"bad\xff.go"}}); err == nil {
		t.Fatal("argv bytes normalized")
	}
	if _, err := projectInputTree(context.Background(), "bad\xff"); err == nil {
		t.Fatal("directory bytes normalized")
	}
	path := filepath.Join(t.TempDir(), "tool\xff")
	if err := os.WriteFile(path, []byte("not started"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := projectToolIdentity(context.Background(), path); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatal("physical tool identity normalized", err)
	}
}
