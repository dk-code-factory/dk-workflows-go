package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
)

func TestValidationProductionPluginRunsExactGoTestsInBothProfiles(t *testing.T) {
	// Keep serial: seedCachedGoDependency changes process-wide GOMODCACHE for in-process plugin calls.
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			// Keep serial: each profile changes process-wide GOMODCACHE through seedCachedGoDependency.
			loc := storage.Locations{Home: t.TempDir()}
			checkout := t.TempDir()
			write := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(checkout, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("go.mod", "module example.com/fixture // module identity\n\ngo 1.22\n")
			seedCachedGoDependency(t, checkout)
			write("answer.go", "package fixture\nimport \"example.com/dependency\"\nfunc Answer() int { if dependency.Answer()==\"one\"{return 1};return 0 }\n")
			write("answer_test.go", `package fixture
import("testing";"os")
func TestSelected(t *testing.T){if err:=os.WriteFile("selected-ran",[]byte("actual compiled regression"),0600);err!=nil{t.Fatal(err)};if Answer()!=1{t.Fatal("wrong answer")}}
func TestSelectedFail(t *testing.T){if err:=os.WriteFile("failed-ran",[]byte("actual selected failure"),0600);err!=nil{t.Fatal(err)};t.Fatal("expected selected regression failure")}
func TestExcluded(t *testing.T){_ = os.WriteFile("excluded-ran",[]byte("must not run"),0600);t.Fatal("unselected test executed")}
`)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
			defer cancel()
			inR, inW := io.Pipe()
			outR, outW := io.Pipe()
			done := make(chan error, 1)
			go func() {
				var diag bytes.Buffer
				err := pluginCommand(ctx, []string{"serve", "--runtime", filepath.Join(t.TempDir(), "unused-native-runtime")}, inR, outW, &diag, loc)
				_ = outW.Close()
				done <- err
			}()
			t.Cleanup(func() {
				_ = inW.Close()
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(15 * time.Second):
					cancel()
					t.Error("plugin shutdown exceeded bound")
				}
				_ = outR.Close()
			})
			encoder, decoder := json.NewEncoder(inW), json.NewDecoder(outR)
			number := 0
			if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "id": "init", "method": "initialize", "params": value.Map{"protocolVersion": "2025-06-18"}}); err != nil {
				t.Fatal(err)
			}
			var initialized value.Map
			if err := decoder.Decode(&initialized); err != nil || initialized["error"] != nil {
				t.Fatal(initialized, err)
			}
			if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
				t.Fatal(err)
			}
			invoke := func(name string, args any) value.Map {
				t.Helper()
				number++
				id := strconv.Itoa(number)
				if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": value.Map{"name": name, "arguments": args}}); err != nil {
					t.Fatal(err)
				}
				var reply value.Map
				if err := decoder.Decode(&reply); err != nil {
					t.Fatal(err)
				}
				result := value.Obj(reply["result"])
				if reply["error"] != nil || result["isError"] == true {
					t.Fatal(reply)
				}
				return value.Obj(result["structuredContent"])
			}
			launch := func(name string) value.Map {
				t.Helper()
				selection := config.GoTestSelection{Path: "answer_test.go", Name: name}
				accepted := invoke("start_workflow", plugin.Input{Skill: config.ValidationSkill, Request: "Run exactly the selected regression locally, including compilation", Directory: checkout, Validation: &config.ValidationOptions{BroadLocation: location, TargetedTests: []config.GoTestSelection{selection}}, Inputs: value.Map{"operation": workflow.GoTestOperationID(selection)}})
				for n := 0; n < 80; n++ {
					result := invoke("wait_workflow", value.Map{"id": accepted["id"], "wait_seconds": 1})
					if result["state"] != "queued" && result["state"] != "running" {
						return result
					}
				}
				t.Fatal("validation did not finish")
				return nil
			}
			result := launch("TestSelected")
			report := value.Obj(value.Obj(value.Obj(result["result"])["report"])["validation"])
			if result["state"] != "succeeded" || value.Int(report["exit_status"]) != 0 || report["selected_test_ran"] != true || report["selected_test_result"] != "pass" || report["necessary_compilation"] != true || report["route"] != "local" {
				t.Fatal("actual targeted validation failed", result)
			}
			if b, err := os.ReadFile(filepath.Join(checkout, "selected-ran")); err != nil || string(b) != "actual compiled regression" {
				t.Fatal("test never executed native compiled code", string(b), err)
			}
			if _, err := os.Stat(filepath.Join(checkout, "excluded-ran")); !os.IsNotExist(err) {
				t.Fatal("unselected test executed", err)
			}
			t.Logf("profile=%s selected=TestSelected exit=%d event=%s native marker verified; excluded test absent", location, value.Int(report["exit_status"]), report["selected_test_result"])
			failed := launch("TestSelectedFail")
			failedReport := value.Obj(value.Obj(value.Obj(failed["result"])["report"])["validation"])
			if failed["state"] != "blocked" || failedReport["selected_test_ran"] != true || failedReport["selected_test_result"] != "fail" || !strings.Contains(value.String(failedReport["output"]), "expected selected regression failure") {
				t.Fatal("selected failure was hidden", failed)
			}
			t.Logf("profile=%s selected=TestSelectedFail exit=%d event=%s expected regression failure verified", location, value.Int(failedReport["exit_status"]), failedReport["selected_test_result"])
			write("answer.go", "package fixture\nfunc Answer() int { return unknownIdentifier }\n")
			compilation := launch("TestSelected")
			compileReport := value.Obj(value.Obj(value.Obj(compilation["result"])["report"])["validation"])
			if compilation["state"] != "blocked" || value.Int(compileReport["exit_status"]) == 0 || compileReport["selected_test_ran"] != false || !strings.Contains(value.String(compileReport["output"])+value.String(compileReport["stderr"]), "unknownIdentifier") {
				t.Fatal("necessary compilation failure was hidden", compilation)
			}
			t.Logf("profile=%s compile-failure exit=%d selected-ran=%v unknownIdentifier diagnostic verified", location, value.Int(compileReport["exit_status"]), compileReport["selected_test_ran"])
			// Repair stays local with the same selected test/profile; no CI scheduling,
			// native model, broad suite or arbitrary executable is needed.
			write("answer.go", "package fixture\nfunc Answer() int { return 1 }\n")
			repaired := launch("TestSelected")
			if repaired["state"] != "succeeded" {
				t.Fatal("local repair failed", repaired)
			}
			t.Logf("profile=%s repaired selected test succeeded locally", location)
		})
	}
}

// seedCachedGoDependency constructs a task-private file proxy, then uses Go's
// offline module download to establish the real cache layout and go.sum entries.
// It never writes a shared module cache or accesses the network.
func seedCachedGoDependency(t *testing.T, checkout string) string {
	t.Helper()
	cache, proxy := t.TempDir(), t.TempDir()
	t.Setenv("GOMODCACHE", cache)
	const module = "example.com/dependency"
	const version = "v1.0.0"
	mod := "module " + module + "\n\ngo 1.22\n"
	files := map[string]string{"go.mod": mod, "answer.go": "package dependency\nimport _ \"embed\"\n//go:embed answer.txt\nvar answer string\nfunc Answer()string{return answer}\n", "answer.txt": "one", "unused_test.go": "package dependency\nimport(_ \"missing.example/unused-tests\";\"testing\")\nfunc TestUnused(t *testing.T){t.Fatal(\"must not run\")}\n"}
	versionDir := filepath.Join(proxy, module, "@v")
	if err := os.MkdirAll(versionDir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{version + ".mod": mod, version + ".info": `{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`, "list": version + "\n"} {
		if err := os.WriteFile(filepath.Join(versionDir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	zipFile, err := os.Create(filepath.Join(versionDir, version+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(zipFile)
	for name, body := range files {
		entry, err := archive.Create(module + "@" + version + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(entry, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipFile.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "go.mod"), []byte("module example.com/fixture\n\ngo 1.22\n\nrequire "+module+" "+version+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "mod", "download", module+"@"+version)
	command.Dir = checkout
	command.Env = append(os.Environ(), "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOSUMDB=off", "GOPROXY="+(&url.URL{Scheme: "file", Path: proxy}).String())
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatal("private offline module fixture", string(output), err)
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(cache, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0700)
			}
			return nil
		})
	})
	return filepath.Join(cache, module+"@"+version)
}

func TestValidationCLIInitialAdmissionHonorsCancellation(t *testing.T) {
	// Keep serial: the CLI resolves its metadata shim through process-wide PATH.
	checkout := t.TempDir()
	for name, body := range map[string]string{"go.mod": "module example.com/fixture\n\ngo 1.22\n", "answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"} {
		if err := os.WriteFile(filepath.Join(checkout, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	selection := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	input := filepath.Join(t.TempDir(), "request.json")
	requestBytes, err := json.Marshal(workflow.Request{ID: "cancel-initial-validation", Invocation: config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}, Required: true}, Inputs: value.Map{"operation": workflow.GoTestOperationID(selection)}, Validation: &config.ValidationOptions{BroadLocation: "ci", TargetedTests: []config.GoTestSelection{selection}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(input, requestBytes, 0600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "metadata-starts")
	stop := filepath.Join(t.TempDir(), "stop")
	toolDir := t.TempDir()
	// The production gate admits native tools only. Compile this controlled
	// metadata fixture before replacing PATH; no shell/interpreter fallback.
	source := "package main\nimport(\"os\";\"time\")\nfunc main(){if e:=os.WriteFile(" + strconv.Quote(marker) + ",[]byte(\"started\"),0600);e!=nil{os.Exit(2)};for{if _,e:=os.Stat(" + strconv.Quote(stop) + ");e==nil{return};time.Sleep(time.Millisecond)}}\n"
	fixtureSource := filepath.Join(toolDir, "fixture.go")
	if err = os.WriteFile(fixtureSource, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	compileCtx, compileCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer compileCancel()
	compiler := exec.CommandContext(compileCtx, "go", "build", "-o", filepath.Join(toolDir, "go"), fixtureSource)
	compiler.Env = append(os.Environ(), "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local")
	if output, compileErr := compiler.CombinedOutput(); compileErr != nil {
		t.Fatalf("necessary native metadata fixture compilation: %v: %s", compileErr, output)
	}
	t.Setenv("PATH", toolDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, diagnostics bytes.Buffer
	done := make(chan error, 1)
	completed := false
	runtimeDirectory := filepath.Join(t.TempDir(), "unused-runtime")
	loc := storage.Locations{Home: t.TempDir()}
	go func() {
		done <- command(ctx, []string{"run", "--runtime", runtimeDirectory, "--input", input, "--repository", "github.com/o/r", "--directory", checkout}, &out, &diagnostics, loc)
	}()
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
		case err := <-done:
			completed = true
			t.Fatal("CLI returned before native metadata started", err, out.String(), diagnostics.String())
		case <-deadline.C:
			t.Fatal("CLI metadata never started")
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
			t.Fatal("CLI cancellation was suppressed", err, out.String(), diagnostics.String())
		}
	case <-time.After(4 * time.Second):
		t.Fatal("CLI initial native admission ignored cancellation")
	}
}
