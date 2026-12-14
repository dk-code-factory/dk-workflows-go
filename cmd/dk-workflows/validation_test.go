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
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
)

func TestValidationProductionPluginRunsExactGoTestsInBothProfiles(t *testing.T) {
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			loc := storage.Locations{Home: t.TempDir()}
			checkout := t.TempDir()
			write := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(checkout, name), []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("go.mod", "module example.com/fixture // module identity\n\ngo 1.22\n")
			write("answer.go", "package fixture\nfunc Answer() int { return 1 }\n")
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
			if compilation["state"] != "blocked" || value.Int(compileReport["exit_status"]) == 0 || compileReport["selected_test_ran"] != false || !strings.Contains(value.String(compileReport["output"]), "unknownIdentifier") {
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
