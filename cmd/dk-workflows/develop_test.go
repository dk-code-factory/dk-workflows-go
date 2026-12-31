package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// Separate OS processes exercise the production CLI and plugin server with a
// fixture-only gh on PATH. No live GitHub or native model call is possible.
func TestDevelopmentProcessBoundary(t *testing.T) {
	t.Parallel()
	root := os.Getenv("DK_DEVELOP_FIXTURE")
	if root == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	loc := storage.Locations{Home: filepath.Join(root, "private")}
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv("DK_DEVELOP_ARGS")), &args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if len(args) == 1 && args[0] == "diagnostic-exit" {
		fmt.Fprintln(os.Stderr, "retained child diagnostic before stdout EOF")
		_ = os.Stdout.Close()
		os.Exit(2)
	}
	var err error
	if len(args) > 0 && args[0] == "plugin" {
		err = pluginCommand(ctx, args[1:], os.Stdin, os.Stdout, os.Stderr, loc)
	} else {
		err = command(ctx, args, os.Stdout, os.Stderr, loc)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}
func developmentChild(t *testing.T, root string, args ...string) (*exec.Cmd, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	encoded, _ := json.Marshal(args)
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDevelopmentProcessBoundary$", "-test.timeout=14s")
	child.Env = append(os.Environ(), "DK_DEVELOP_FIXTURE="+root, "DK_DEVELOP_ARGS="+string(encoded), "PATH="+root+string(os.PathListSeparator)+os.Getenv("PATH"))
	child.WaitDelay = 250 * time.Millisecond
	cleanup := isolateLifecycleHelper(child)
	return child, sync.OnceFunc(func() { cancel(); cleanup() })
}

// startDevelopmentProcess owns the single Wait from successful Start onward.
// Failure cleanup stops the isolated group and joins that same result; callers
// may observe it repeatedly without a second os/exec Wait.
func startDevelopmentProcess(t *testing.T, child *exec.Cmd, stop func()) (func() error, error) {
	t.Helper()
	done := make(chan struct{})
	var waitErr error
	started := false
	t.Cleanup(func() {
		stop()
		if !started {
			return
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("development child did not stop and reap within cleanup bound")
		}
	})
	if err := child.Start(); err != nil {
		return nil, err
	}
	started = true
	go func() {
		waitErr = child.Wait()
		close(done)
	}()
	return func() error { <-done; return waitErr }, nil
}

// A failed decode can precede the stderr copier's completion. Stop and join
// the existing Wait owner before reading its buffer, including in Fatal args.
func decodeDevelopmentReply(decoder *json.Decoder, stop func(), wait func() error, diagnostics *bytes.Buffer) (value.Map, error) {
	var reply value.Map
	if err := decoder.Decode(&reply); err != nil {
		stop()
		waitErr := wait()
		return nil, fmt.Errorf("decode MCP response: %w; child: %v; stderr: %s", err, waitErr, diagnostics.String())
	}
	return reply, nil
}

func developmentCLI(t *testing.T, root string, args ...string) value.Map {
	t.Helper()
	child, cleanup := developmentChild(t, root, append([]string{"develop"}, args...)...)
	defer cleanup()
	var out, diag bytes.Buffer
	child.Stdout, child.Stderr = &out, &diag
	if err := child.Run(); err != nil {
		t.Fatal(err, out.String(), diag.String())
	}
	v, err := value.Object(out.Bytes())
	if err != nil {
		t.Fatal(err, out.String())
	}
	return v
}
func developmentCheckout(t *testing.T, root string) string {
	t.Helper()
	dir := filepath.Join(root, "checkout")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
		if _, err := tasks.Git(context.Background(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Any unplanned gh call exits nonzero. Every fixture call is read-only.
	script := `#!/bin/sh
[ "$5" = GET ] || exit 9
printf '%s\n' "$6" >> "$(dirname "$0")/gh-reads"
case "$6" in
 repos/o/r/issues/7) printf '%s\n' '{"number":7,"html_url":"https://github.com/o/r/issues/7","updated_at":"2026-12-14T00:00:00Z","title":"Repair parser","body":"Acceptance criteria\n- [ ] Preserve bytes\n- [ ] Add regression test"}' ;;
 repos/o/r/pulls/9) printf '%s\n' '{"number":9,"html_url":"https://github.com/o/r/pull/9","state":"open","draft":true,"merged":false,"user":{"id":7},"head":{"sha":"head","ref":"topic","repo":{"full_name":"o/r"}},"base":{"sha":"base","ref":"main","repo":{"full_name":"o/r"}}}' ;;
 repos/o/r/git/ref/heads/main) printf '%s\n' '{"object":{"sha":"base"}}' ;;
 repos/o/r/git/ref/heads/topic) printf '%s\n' '{"object":{"sha":"head"}}' ;;
 *) exit 8 ;;
esac
`
	if err := os.WriteFile(filepath.Join(root, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}
func TestDevelopmentCLIAndPluginRestart(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"issue", "plain", "originless"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := developmentCheckout(t, root)
			if kind == "originless" {
				if _, err := tasks.Git(context.Background(), dir, "remote", "remove", "origin"); err != nil {
					t.Fatal(err)
				}
			}
			request := "Repair parser. Ask before changes to secret.go.\n- [ ] Preserve bytes\n- [ ] Add regression test\n$(original literal)"
			source := ""
			if kind == "issue" {
				source = "https://github.com/o/r/issues/7"
				request = "Implement " + source + ". Ask before changes to secret.go.\n$(original literal)"
			}
			in := plugin.Input{Directory: dir, Request: request, Development: &plugin.DevelopmentOptions{Issue: source, LinkPR: true}, Inputs: value.Map{"large": json.Number("9007199254740993")}, Validation: &config.ValidationOptions{BroadLocation: "ci", Constraints: []string{"no_local_broad"}}, DecisionPolicies: &policies.Admission{Policies: []policies.Policy{{ID: "secret", Source: policies.Source{Kind: "request", Quote: "Ask before changes to secret.go."}, Instruction: "Ask before changes to secret.go.", Scope: policies.Scope{Paths: []decisions.Selector{{Kind: "file", Path: "secret.go"}}}, Interpretation: "structured"}}}}
			input := filepath.Join(root, "request.json")
			if err := storage.Write(input, in); err != nil {
				t.Fatal(err)
			}
			first := developmentCLI(t, root, "--input", input)
			id := value.String(first["id"])
			if len(id) != 32 || first["state"] != "blocked" || first["pr"] != "" || first["original_request"] != request {
				t.Fatal(first)
			}
			admitted := value.Obj(first["development"])
			rows := value.List(admitted["criteria"])
			expectedKind, expectedRepository := "request", "github.com/o/r"
			if kind == "issue" {
				expectedKind = "issue"
			}
			if kind == "originless" {
				physical, err := filepath.EvalSymlinks(dir)
				if err != nil {
					t.Fatal(err)
				}
				expectedRepository = "path:" + physical
			}
			if admitted["kind"] != expectedKind || len(rows) != 2 || value.Obj(rows[0])["text"] != "Preserve bytes" || value.Int(value.Obj(rows[0])["line"]) != 2 || admitted["repository"] != expectedRepository || admitted["source"] == "" || admitted["source_version"] == "" {
				t.Fatal(first)
			}
			loc := storage.Locations{Home: filepath.Join(root, "private")}
			stateRoot, _ := loc.Path("tasks")
			runDir := filepath.Join(stateRoot, "plugin-runs", id)
			original, _ := os.ReadFile(filepath.Join(runDir, "run.json"))
			controlBefore, _ := os.ReadFile(filepath.Join(runDir, "control.json"))
			// Fill the normal page after losing the unkeyed response. Recovery
			// must be possible from bounded read-only CLI/MCP listing alone.
			for n := 0; n < 21; n++ {
				later, decodeErr := value.Object(original)
				if decodeErr != nil {
					t.Fatal(decodeErr)
				}
				laterID := tasks.ID()
				later["id"] = laterID
				later["created"] = time.Now().UTC()
				later["input"] = value.Map{"skill": "dk-workflows:dk-code-simplify", "directory": value.Obj(later["input"])["directory"], "request": "Later unrelated fixture"}
				delete(later, "development")
				delete(later, "development_pr")
				delete(later, "validation_profile")
				delete(later, "policy_version")
				delete(later, "policy_digest")
				delete(later, "policy_decision_version")
				later["validation_version"] = 0
				if err := storage.Write(filepath.Join(stateRoot, "plugin-runs", laterID, "run.json"), later); err != nil {
					t.Fatal(err)
				}
			}
			cliPage := developmentCLI(t, root, "list", "--directory", dir)
			if cliPage["next_before"] == "" {
				t.Fatal("CLI omitted recovery cursor", cliPage)
			}
			cliOlder := developmentCLI(t, root, "list", "--directory", dir, "--before", value.String(cliPage["next_before"]))
			if old := value.List(cliOlder["runs"]); len(old) != 1 || value.Obj(old[0])["id"] != id {
				t.Fatal("CLI could not recover older unkeyed admission", cliOlder)
			}

			// Lose the returned admission identity deliberately: a new server lists it.
			child, cleanup := developmentChild(t, root, "plugin", "serve", "--runtime", filepath.Join(root, "missing-runtime"))
			defer cleanup()
			stdin, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var diag bytes.Buffer
			child.Stderr = &diag
			waitChild, err := startDevelopmentProcess(t, child, cleanup)
			if err != nil {
				t.Fatal(err)
			}
			encoder, decoder := json.NewEncoder(stdin), json.NewDecoder(stdout)
			decoder.UseNumber()
			callNumber := 0
			call := func(method string, params any) value.Map {
				t.Helper()
				callNumber++
				callID := fmt.Sprintf("develop-%d", callNumber)
				if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "id": callID, "method": method, "params": params}); err != nil {
					t.Fatal(err)
				}
				reply, err := decodeDevelopmentReply(decoder, cleanup, waitChild, &diag)
				if err != nil {
					t.Fatal(err)
				}
				if reply["jsonrpc"] != "2.0" || reply["id"] != callID || reply["error"] != nil || value.Obj(reply["result"]) == nil {
					t.Fatal("invalid MCP response", reply)
				}
				return value.Obj(reply["result"])
			}
			call("initialize", value.Map{"protocolVersion": "2025-06-18"})
			if err = encoder.Encode(value.Map{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
				t.Fatal(err)
			}
			invoke := func(name string, args any) value.Map {
				t.Helper()
				result := call("tools/call", value.Map{"name": name, "arguments": args})
				if result["isError"] == true || value.Obj(result["structuredContent"]) == nil {
					t.Fatal(result)
				}
				return value.Obj(result["structuredContent"])
			}
			listed := invoke("list_workflows", value.Map{"directory": dir})
			if len(value.List(listed["runs"])) != 20 || listed["next_before"] == "" {
				t.Fatal("MCP listing omitted bounded recovery cursor", listed)
			}
			older := invoke("list_workflows", value.Map{"directory": dir, "before": listed["next_before"]})
			runs := value.List(older["runs"])
			if len(runs) != 2 || value.Obj(runs[1])["id"] != id || older["next_before"] != "" {
				t.Fatal("MCP could not recover older unkeyed admission", older)
			}
			status := invoke("workflow_status", value.Map{"id": id})
			if !value.Equal(status["development"], first["development"]) || !value.Equal(status["original_authorization"], first["original_authorization"]) || !value.Equal(status["decision_policies"], first["decision_policies"]) {
				t.Fatal("restart changed authority/source", status, first)
			}
			// Even an accidental identical admission is reconciled, without re-fetching.
			in.Skill = config.DevelopSkill
			duplicate := invoke("start_workflow", in)
			if duplicate["id"] != id {
				t.Fatal(duplicate)
			}
			invoke("resume_workflow", value.Map{"id": id})
			for n := 0; n < 10; n++ {
				status = invoke("wait_workflow", value.Map{"id": id, "wait_seconds": 5})
				if status["state"] != "queued" && status["state"] != "running" {
					break
				}
			}
			if status["state"] != "blocked" || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "native-model" {
				t.Fatal(status)
			}
			// The terminal status can precede release of the owner's lock.
			// Retry only that transition and retain any other MCP diagnostic.
			var linked value.Map
			deadline := time.Now().Add(5 * time.Second)
			for {
				linkArgs := value.Map{"id": id, "pr": "https://github.com/o/r/pull/9"}
				if kind == "originless" {
					linkArgs["repository"] = "github.com/o/r"
				}
				result := call("tools/call", value.Map{"name": "link_development_pr", "arguments": linkArgs})
				if result["isError"] != true {
					linked = value.Obj(result["structuredContent"])
					break
				}
				content := value.List(result["content"])
				if len(content) != 1 || value.Obj(content[0])["text"] != "workflow is owned; wait for terminal status before linking" || time.Now().After(deadline) {
					t.Fatal("development link failed", result)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if value.Obj(linked["development_pr"])["url"] != "https://github.com/o/r/pull/9" || linked["pr"] != "" || linked["id"] != id {
				t.Fatal(linked)
			}
			invoke("resume_workflow", value.Map{"id": id})
			for n := 0; n < 10; n++ {
				status = invoke("wait_workflow", value.Map{"id": id, "wait_seconds": 5})
				if status["state"] != "queued" && status["state"] != "running" {
					break
				}
			}
			if status["state"] != "blocked" || value.Obj(value.Obj(status["result"])["report"])["pr"] != "https://github.com/o/r/pull/9" {
				t.Fatal("linked request did not resume with original identity", status)
			}
			if err = stdin.Close(); err != nil {
				t.Fatal(err)
			}
			if err = waitChild(); err != nil {
				t.Fatal(err, diag.String())
			}
			after := developmentCLI(t, root, "status", "--id", id)
			if !value.Equal(after["development"], first["development"]) || after["original_request"] != request || value.Obj(after["development_pr"])["url"] != "https://github.com/o/r/pull/9" {
				t.Fatal(after)
			}
			retained, err := storage.Read(filepath.Join(runDir, "run.json"))
			if err != nil {
				t.Fatal(err)
			}
			if value.Obj(retained["input"])["pr"] != nil || value.Obj(value.Obj(retained["input"])["inputs"])["large"] != json.Number("9007199254740993") {
				t.Fatal("original task identity/JSON integer changed", retained)
			}
			beforeMap, _ := value.Object(original)
			if !value.Equal(beforeMap["input"], retained["input"]) {
				t.Fatal("PR association rewrote original input")
			}
			controlAfter, _ := os.ReadFile(filepath.Join(runDir, "control.json"))
			if !bytes.Equal(controlBefore, controlAfter) {
				t.Fatal("association/resume changed original control history", string(controlAfter))
			}
			reads, _ := os.ReadFile(filepath.Join(root, "gh-reads"))
			if kind == "issue" && strings.Count(string(reads), "repos/o/r/issues/7") != 1 {
				t.Fatal("admission re-fetched or duplicated source", string(reads))
			}
			if _, err = os.Stat(filepath.Join(root, "missing-runtime")); !os.IsNotExist(err) {
				t.Fatal("admission launched model runtime", err)
			}
		})
	}
}

func TestDevelopmentCLIPreservesRepositoryPreparationBeforeNativeLaunch(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"transport", "saved-user", "saved-repository", "invocation"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := developmentCheckout(t, root)
			loc := storage.Locations{Home: filepath.Join(root, "private")}
			in := plugin.Input{Directory: dir, Request: "Repair parser", ReuseContract: "offline unavailable source fixture v1", Development: &plugin.DevelopmentOptions{}}
			args := []string{"--input", filepath.Join(root, "request.json"), "--runtime", filepath.Join(root, "unprepared")}
			if source == "transport" {
				args = append(args, "--model", "gpt-fixture")
			}
			if source == "invocation" {
				in.Agent = value.Map{"model": "gpt-invocation"}
			}
			if strings.HasPrefix(source, "saved-") {
				scope := ""
				if source == "saved-repository" {
					scope = "github.com/o/r"
				}
				path, err := (config.Loader{Locations: loc}).ScopePath(scope)
				if err != nil {
					t.Fatal(err)
				}
				if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-issue-alternatives": value.Map{"agent": value.Map{"model": "gpt-saved-alternatives"}}}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := storage.Write(args[1], in); err != nil {
				t.Fatal(err)
			}
			// The fake gh rejects repository metadata. Reaching this real bound
			// assessment preparation proves configured models pass dispatch, while
			// deliberately stopping before any native semantic launch or quota use.
			status := developmentCLI(t, root, args...)
			id := value.String(status["id"])
			if status["state"] != "blocked" || value.Obj(value.Obj(status["result"])["report"])["prerequisite"] != "assessment" || !strings.Contains(value.String(status["error"]), "GitHub GET request failed") {
				t.Fatal(status)
			}
			reads, err := os.ReadFile(filepath.Join(root, "gh-reads"))
			if err != nil || !strings.Contains(string(reads), "repos/o/r\n") {
				t.Fatal("runtime did not preserve repository source preparation", string(reads), err)
			}
			stateRoot, _ := loc.Path("tasks")
			control, err := storage.Read(filepath.Join(stateRoot, "plugin-runs", id, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			if len(value.Obj(control["tasks"])) != 0 {
				t.Fatal("source failure launched native or implementation work", control)
			}
			if _, err = os.Stat(filepath.Join(stateRoot, "native-results")); !os.IsNotExist(err) {
				t.Fatal("offline source failure reached native submission", err)
			}
			original, err := plugin.RetainedDevelopment(loc, id)
			if err != nil || !value.Equal(original.Agent, in.Agent) {
				t.Fatal("model resolution rewrote retained invocation authority", original, err)
			}
			request, err := storage.Read(filepath.Join(stateRoot, "plugin-runs", id, "request.json"))
			if err != nil || !value.Equal(value.Obj(value.Obj(request["invocation"])["agent"]), in.Agent) {
				t.Fatal("dispatch replaced original agent controls with resolved defaults", request, err)
			}
		})
	}
}

func TestDevelopmentCLIFailedPreparationRetainsInspectableID(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := developmentCheckout(t, root)
	subdir := filepath.Join(source, "subdir")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(root, "failed.json")
	if err := storage.Write(input, plugin.Input{Directory: subdir, Request: "Original managed request", ManagedWorkspace: true}); err != nil {
		t.Fatal(err)
	}
	child, cleanup := developmentChild(t, root, "develop", "--input", input)
	defer cleanup()
	var out, diag bytes.Buffer
	child.Stdout, child.Stderr = &out, &diag
	if err := child.Run(); err == nil || !strings.Contains(diag.String(), "physical checkout root") {
		t.Fatal("fixture did not fail at real preparation boundary", err, out.String(), diag.String())
	}
	loc := storage.Locations{Home: filepath.Join(root, "private")}
	stateRoot, _ := loc.Path("tasks")
	entries, err := os.ReadDir(filepath.Join(stateRoot, "plugin-runs"))
	if err != nil {
		t.Fatal(err)
	}
	id := ""
	for _, entry := range entries {
		if len(entry.Name()) == 32 && entry.IsDir() {
			if id != "" {
				t.Fatal("more than one partial attempt")
			}
			id = entry.Name()
		}
	}
	if id == "" || !strings.Contains(diag.String(), id) {
		t.Fatal("failed response omitted retained ID", diag.String())
	}
	before, _ := os.ReadFile(filepath.Join(stateRoot, "plugin-runs", id, "control.json"))
	listed := developmentCLI(t, root, "list", "--directory", subdir)
	rows := value.List(listed["runs"])
	if len(rows) != 1 || value.Obj(rows[0])["id"] != id {
		t.Fatal("partial ID cannot be recovered through actual CLI", listed)
	}
	status := developmentCLI(t, root, "status", "--id", id)
	if status["admission_status"] != "envelope_missing" || status["resumable"] != false || status["state"] != "interrupted" {
		t.Fatal(status)
	}
	valid := filepath.Join(root, "valid.json")
	if err = storage.Write(valid, plugin.Input{Directory: source, Request: "Distinct plain request"}); err != nil {
		t.Fatal(err)
	}
	next := developmentCLI(t, root, "--input", valid)
	if next["state"] != "blocked" || next["id"] == id {
		t.Fatal("partial preparation poisoned valid later request", next)
	}
	after, _ := os.ReadFile(filepath.Join(stateRoot, "plugin-runs", id, "control.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("partial was reset during CLI recovery")
	}
}

func TestDevelopmentAsyncFailureCleanupStopsAndReaps(t *testing.T) {
	if root := os.Getenv("DK_DEVELOP_CLEANUP_FAILURE"); root != "" {
		child, stop := developmentChild(t, root, "plugin", "serve", "--runtime", filepath.Join(root, "missing-runtime"))
		var wait func() error
		t.Cleanup(func() {
			if child.Process == nil || child.ProcessState == nil || wait == nil {
				t.Error("failure cleanup did not reap the started child")
				return
			}
			// Both observations join the same Wait, including after cleanup.
			first, second := wait(), wait()
			if fmt.Sprint(first) != fmt.Sprint(second) {
				t.Error("cleanup changed the retained Wait result")
				return
			}
			if err := os.WriteFile(filepath.Join(root, "reaped"), []byte("single Wait complete"), 0600); err != nil {
				t.Error(err)
			}
		})
		stdin, err := child.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stdin.Close() })
		wait, err = startDevelopmentProcess(t, child, stop)
		if err != nil {
			t.Fatal(err)
		}
		t.Fatal("intentional protocol assertion failure after Start")
	}
	t.Parallel()
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDevelopmentAsyncFailureCleanupStopsAndReaps$", "-test.timeout=9s")
	child.Env = append(os.Environ(), "DK_DEVELOP_CLEANUP_FAILURE="+root)
	child.WaitDelay = 250 * time.Millisecond
	stop := isolateLifecycleHelper(child)
	defer stop()
	var diagnostics bytes.Buffer
	child.Stdout, child.Stderr = &diagnostics, &diagnostics
	started := time.Now()
	if err := child.Run(); err == nil || ctx.Err() != nil || !strings.Contains(diagnostics.String(), "intentional protocol assertion failure after Start") {
		t.Fatal("failure fixture did not take expected assertion path", err, diagnostics.String())
	}
	if marker, err := os.ReadFile(filepath.Join(root, "reaped")); err != nil || string(marker) != "single Wait complete" || time.Since(started) > 7*time.Second {
		t.Fatal("fatal assertion did not boundedly stop and reap", string(marker), err, diagnostics.String())
	}
}

func TestDevelopmentAsyncStartFailureCleanupIsSafe(t *testing.T) {
	t.Parallel()
	stopped := false
	t.Run("failed-start", func(t *testing.T) {
		child := exec.Command(filepath.Join(t.TempDir(), "missing-child"))
		wait, err := startDevelopmentProcess(t, child, func() { stopped = true })
		if err == nil || wait != nil || child.Process != nil {
			t.Fatal("fixture did not fail before process ownership", err)
		}
	})
	if !stopped {
		t.Fatal("failed Start skipped context/pipe cleanup")
	}
}

// Hold the real os/exec stderr copier after it receives the child's diagnostic.
// The child can exit/close stdout while that diagnostic is still pending.
type developmentDiagnosticGate struct {
	buffer  *bytes.Buffer
	started chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (g *developmentDiagnosticGate) Write(b []byte) (int, error) {
	g.once.Do(func() { close(g.started) })
	<-g.release
	return g.buffer.Write(b)
}

func TestDevelopmentAsyncDecodeFailureJoinsDiagnosticWriter(t *testing.T) {
	t.Parallel()
	child, cleanup := developmentChild(t, t.TempDir(), "diagnostic-exit")
	stdout, err := child.StdoutPipe()
	if err != nil {
		cleanup()
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	release := make(chan struct{})
	gate := &developmentDiagnosticGate{buffer: &diagnostics, started: make(chan struct{}), release: release}
	child.Stderr = gate
	stop := sync.OnceFunc(func() { close(release); cleanup() })
	defer stop()
	wait, err := startDevelopmentProcess(t, child, stop)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-gate.started:
	case <-time.After(5 * time.Second):
		t.Fatal("child diagnostic never reached the stderr copier")
	}
	started := time.Now()
	_, decodeErr := decodeDevelopmentReply(json.NewDecoder(stdout), stop, wait, &diagnostics)
	if decodeErr == nil || !strings.Contains(decodeErr.Error(), "EOF") || !strings.Contains(decodeErr.Error(), "retained child diagnostic before stdout EOF") {
		t.Fatal("decode failure lost its cause or pending child diagnostic", decodeErr)
	}
	if child.ProcessState == nil || time.Since(started) > 5*time.Second {
		t.Fatal("diagnostic failure did not boundedly join the reaped child")
	}
	if first, second := wait(), wait(); fmt.Sprint(first) != fmt.Sprint(second) {
		t.Fatal("diagnostic observation changed single Wait result", first, second)
	}
}

func developmentNativeRuntimeSupported(goos, goarch string) bool {
	return goos == "linux" && (goarch == "amd64" || goarch == "arm64")
}

func TestDevelopmentNativeRuntimeFixtureHostAdmission(t *testing.T) {
	t.Parallel()
	for _, host := range []struct {
		os, arch string
		allowed  bool
	}{{"linux", "amd64", true}, {"linux", "arm64", true}, {"darwin", "amd64", false}, {"darwin", "arm64", false}, {"linux", "386", false}, {"windows", "amd64", false}} {
		t.Run(host.os+"-"+host.arch, func(t *testing.T) {
			t.Parallel()
			if got := developmentNativeRuntimeSupported(host.os, host.arch); got != host.allowed {
				t.Fatal("fixture admission differs from pinned SDK Linux runtime contract", got, host)
			}
		})
	}
}

func TestDevelopmentOriginlessLinkedProductionRunnerKeepsOriginalScopes(t *testing.T) {
	if !developmentNativeRuntimeSupported(runtime.GOOS, runtime.GOARCH) {
		t.Skip("pinned SDK native fixture requires Linux amd64 or arm64")
	}
	t.Parallel()
	for _, managed := range []bool{false, true} {
		t.Run(fmt.Sprintf("managed-%t", managed), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := developmentCheckout(t, root)
			for _, args := range [][]string{{"remote", "remove", "origin"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "base"}} {
				if _, err := tasks.Git(context.Background(), dir, args...); err != nil {
					t.Fatal(err)
				}
			}
			remote := filepath.Join(root, "remote.git")
			for _, args := range [][]string{{"branch", "-M", "main"}, {"branch", "topic"}, {"clone", "--quiet", "--bare", dir, remote}, {"config", "url.file://" + remote + ".insteadOf", "https://github.com/o/r.git"}} {
				if _, err := tasks.Git(context.Background(), dir, args...); err != nil {
					t.Fatal(err)
				}
			}
			tip, err := tasks.Git(context.Background(), dir, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			scriptPath := filepath.Join(root, "gh")
			script, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatal(err)
			}
			prepared := strings.ReplaceAll(string(script), `"sha":"head"`, `"sha":"`+strings.TrimSpace(string(tip))+`"`)
			prepared = strings.ReplaceAll(prepared, `"sha":"base"`, `"sha":"`+strings.TrimSpace(string(tip))+`"`)
			prepared = strings.Replace(prepared, "case \"$6\" in", "case \"$6\" in\n repos/o/r) printf '%s\\n' '{\"default_branch\":\"master\",\"permissions\":{\"push\":true}}' ;;", 1)
			if err = os.WriteFile(scriptPath, []byte(prepared), 0700); err != nil {
				t.Fatal(err)
			}
			runtime := filepath.Join(root, "prepared")
			if err := agents.PrepareRuntime(runtime); err != nil {
				t.Fatal(err)
			}
			in := plugin.Input{Directory: dir, Request: "Repair parser", ManagedWorkspace: managed, Development: &plugin.DevelopmentOptions{LinkPR: true}, Validation: &config.ValidationOptions{BroadLocation: "ci"}}
			input := filepath.Join(root, "input.json")
			if err := storage.Write(input, in); err != nil {
				t.Fatal(err)
			}
			first := developmentCLI(t, root, "--input", input, "--runtime", runtime)
			id := value.String(first["id"])
			loc := storage.Locations{Home: filepath.Join(root, "private")}
			original, err := plugin.RetainedDevelopment(loc, id)
			if err != nil {
				t.Fatal(err)
			}
			developmentCLI(t, root, "link", "--id", id, "--pr", "https://github.com/o/r/pull/9", "--repository", "github.com/o/r")
			status := developmentCLI(t, root, "resume", "--id", id, "--runtime", runtime, "--model", "gpt-offline-fixture")
			expected := "linked development has no verified issue alternatives"
			if !strings.Contains(value.String(status["error"]), expected) {
				t.Fatal("production runner failed before canonical PR runtime setup", status)
			}
			current, err := plugin.RetainedDevelopment(loc, id)
			if err != nil || !value.Equal(original.SelectedDevelopment, current.SelectedDevelopment) || !value.Equal(original.SelectedValidation, current.SelectedValidation) || current.LinkedRepository != "github.com/o/r" {
				t.Fatal("PR runtime replaced original admission scopes", original, current, err)
			}
			store, err := tasks.New(loc, "github.com/o/r", current.LinkedPR, "")
			if err != nil {
				t.Fatal(err)
			}
			if origin, err := store.DevelopmentOrigin(); err != nil || origin["repository"] != original.SelectedDevelopment.Repository {
				t.Fatal(origin, err)
			}
			stateRoot, _ := loc.Path("tasks")
			if _, err = os.Stat(filepath.Join(stateRoot, "native-results")); !os.IsNotExist(err) {
				t.Fatal("missing original comparison must stop before native submission", err)
			}
		})
	}
}
