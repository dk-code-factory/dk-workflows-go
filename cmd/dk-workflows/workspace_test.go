package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRunUsesRetainedWorkspaceAndRejectsSourceDirectory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	source := t.TempDir()
	for _, args := range [][]string{{"init", "--quiet"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "Base"}} {
		if _, err := tasks.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := strings.Repeat("e", 32)
	identity := value.Hash([]byte("accepted request"))
	if _, err := tasks.CreateWorkflow(ctx, loc, id, source); err != nil {
		t.Fatal(err)
	}
	w, err := gitstate.PrepareWorkspace(ctx, loc, id, source, identity)
	if err != nil {
		t.Fatal(err)
	}
	info, err := w.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	loader := config.Loader{Locations: loc}
	for _, scope := range []struct {
		name    string
		options value.Map
	}{{"github.com/o/r", value.Map{"timeout_seconds": 41}}, {"github.com/override/r", value.Map{"pending_extension_seconds": 17}}} {
		path, err := loader.ScopePath(scope.name)
		if err != nil {
			t.Fatal(err)
		}
		if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": scope.options}}}); err != nil {
			t.Fatal(err)
		}
	}
	request := value.Map{"id": id, "invocation": value.Map{"skill": "dk-workflows:dk-config"}, "inputs": value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"}, "retained_workflow": true, "managed_workspace": value.Map{"source": source, "identity": identity}}
	input := filepath.Join(t.TempDir(), "request.json")
	if err = storage.Write(input, request); err != nil {
		t.Fatal(err)
	}
	var lastRun value.Map
	run := func(directory string, extra ...string) error {
		var out, diag bytes.Buffer
		args := []string{"run", "--input", input, "--runtime", filepath.Join(t.TempDir(), "uninstalled"), "--repository", "github.com/o/r", "--upstream", "github.com/override/r", "--directory", directory, "--run", id}
		err := command(ctx, append(args, extra...), &out, &diag, loc)
		if err == nil {
			lastRun, err = value.Object(out.Bytes())
		}
		return err
	}
	if err = run(source); err == nil || !strings.Contains(err.Error(), "runtime directory") {
		t.Fatal("wrong runtime checkout accepted", err)
	}
	if err = run(info.Directory); err != nil {
		t.Fatal(err)
	}
	effective := value.Obj(value.Obj(value.Obj(lastRun["report"])["configuration"])["options"])
	if value.Int(effective["timeout_seconds"]) != 41 || value.Int(effective["pending_extension_seconds"]) != 17 {
		t.Fatal("explicit repository/upstream overrides lost", lastRun)
	}
	if err = run(info.Directory, "--pr", "https://github.com/other/r/pull/1"); err == nil || !strings.Contains(err.Error(), "explicit repository disagrees") {
		t.Fatal("PR contradiction was accepted", err)
	}
	if err = run(info.Directory, "--run", strings.Repeat("f", 32)); err == nil || !strings.Contains(err.Error(), "retained request identity") {
		t.Fatal("foreign descriptor run accepted", err)
	}
	if err = os.WriteFile(filepath.Join(info.Directory, "foreign"), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = run(info.Directory); err == nil || !strings.Contains(err.Error(), "foreign") {
		t.Fatal("CLI recovery accepted foreign content", err)
	}
}

func managedPluginSession(t *testing.T, loc storage.Locations, runtimeDir string) (func(string, any) value.Map, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var diagnostics bytes.Buffer
		err := pluginCommand(ctx, []string{"serve", "--runtime", runtimeDir}, inR, outW, &diagnostics, loc)
		_ = outW.Close()
		done <- err
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = inW.Close()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(15 * time.Second):
				t.Error("managed plugin session did not stop")
			}
			cancel()
			_ = outR.Close()
		})
	}
	t.Cleanup(stop)
	encoder, decoder := json.NewEncoder(inW), json.NewDecoder(outR)
	call := func(id, method string, params any) value.Map {
		t.Helper()
		request := value.Map{"jsonrpc": "2.0", "method": method, "params": params}
		if id != "" {
			request["id"] = id
		}
		if err := encoder.Encode(request); err != nil {
			t.Fatal(err)
		}
		if id == "" {
			return nil
		}
		var response value.Map
		if err := decoder.Decode(&response); err != nil {
			t.Fatal(err)
		}
		if response["error"] != nil || response["id"] != id {
			t.Fatal(response)
		}
		return value.Obj(response["result"])
	}
	call("init", "initialize", value.Map{"protocolVersion": "2025-06-18"})
	call("", "notifications/initialized", nil)
	number := 0
	invoke := func(name string, args any) value.Map {
		t.Helper()
		number++
		response := call("tool-"+strconv.Itoa(number), "tools/call", value.Map{"name": name, "arguments": args})
		if response["isError"] == true {
			t.Fatal(response)
		}
		return value.Obj(response["structuredContent"])
	}
	return invoke, stop
}
func managedPluginResult(t *testing.T, invoke func(string, any) value.Map, id string) value.Map {
	t.Helper()
	for i := 0; i < 15; i++ {
		result := invoke("wait_workflow", value.Map{"id": id, "wait_seconds": 1})
		if result["state"] != "running" && result["state"] != "queued" {
			return result
		}
	}
	t.Fatal("managed plugin workflow did not terminate")
	return nil
}
func TestPluginManagedWorkspaceKeepsNoOriginRepositoryScopeOnRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	source := t.TempDir()
	for _, args := range [][]string{{"init", "--quiet"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "Base"}, {"remote", "add", "upstream", "https://github.com/upstream/r.git"}} {
		if _, err := tasks.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Git(ctx, source, "remote", "get-url", "origin"); err == nil {
		t.Fatal("fixture unexpectedly has an origin")
	}
	loader := config.Loader{Locations: loc}
	scopeFiles := map[string][]byte{}
	for _, scope := range []struct {
		name    string
		options value.Map
	}{{"", value.Map{"timeout_seconds": 77}}, {"github.com/upstream/r", value.Map{"pending_extension_seconds": 19}}, {"path:" + source, value.Map{"timeout_seconds": 23}}} {
		path, err := loader.ScopePath(scope.name)
		if err != nil {
			t.Fatal(err)
		}
		if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": scope.options}}}); err != nil {
			t.Fatal(err)
		}
		scopeFiles[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	runtimeDir := filepath.Join(t.TempDir(), "uninstalled")
	invoke, stop := managedPluginSession(t, loc, runtimeDir)
	accepted := plugin.Input{Skill: "dk-workflows:dk-config", Request: "Inspect the accepted source repository CI settings", Directory: source, ManagedWorkspace: true, Inputs: value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"}}
	started := invoke("start_workflow", accepted)
	id := value.String(started["id"])
	result := managedPluginResult(t, invoke, id)
	assertScope := func(result value.Map, want int) {
		t.Helper()
		if result["state"] != "succeeded" {
			t.Fatal(result)
		}
		configuration := value.Obj(value.Obj(value.Obj(result["result"])["report"])["configuration"])
		options := value.Obj(configuration["options"])
		if value.Int(options["timeout_seconds"]) != want || value.Int(options["pending_extension_seconds"]) != 19 {
			t.Fatal("source repository/upstream scope lost", result)
		}
	}
	assertScope(result, 23)
	root, _ := loc.Path("tasks")
	runPath := filepath.Join(root, "plugin-runs", id, "run.json")
	controlPath := filepath.Join(root, "plugin-runs", id, "control.json")
	controlBefore, err := os.ReadFile(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	invoke, stop = managedPluginSession(t, loc, runtimeDir)
	resumed := invoke("resume_workflow", value.Map{"id": id})
	assertScope(resumed, 23)
	if resumed["id"] != id || resumed["workspace_branch"] != started["workspace_branch"] {
		t.Fatal("restart changed workspace identity", resumed)
	}
	if current, err := os.ReadFile(controlPath); err != nil || !bytes.Equal(current, controlBefore) {
		t.Fatal("restart changed accepted control/budgets", err)
	}
	// Invocation options still override saved source-scoped configuration.
	overridden := accepted
	overridden.Inputs = value.Merge(accepted.Inputs, value.Map{"options": value.Map{"timeout_seconds": 31}})
	overrideRun := invoke("start_workflow", overridden)
	assertScope(managedPluginResult(t, invoke, value.String(overrideRun["id"])), 31)
	stop()
	retained, err := storage.Read(runPath)
	if err != nil {
		t.Fatal(err)
	}
	original := value.Obj(retained["input"])
	if original["directory"] != source || original["request"] != accepted.Request || original["managed_workspace"] != true {
		t.Fatal("accepted request changed", original)
	}
	request, err := storage.Read(filepath.Join(root, "plugin-runs", id, "request.json"))
	if err != nil || value.Obj(request["managed_workspace"])["source"] != source {
		t.Fatal("retained descriptor lost source binding", request, err)
	}
	for path, before := range scopeFiles {
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
			t.Fatal("scope read rewrote saved configuration", path, err)
		}
	}
	if _, err = os.Stat(runtimeDir); !os.IsNotExist(err) {
		t.Fatal("deterministic fixture accessed native runtime", err)
	}
}
