package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestConfigurationCLIAdmissionAndReadOnlySetup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	repo := "github.com/o/r"
	if err := os.WriteFile(filepath.Join(directory, "AGENTS.md"), []byte("Keep broad validation in CI."), 0600); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(t.TempDir(), "admission.json")
	a := config.Admission{ID: "cli-46", Scope: repo, Domain: "settings", Expected: value.MustDigest(value.Map{}), Patch: value.Map{"validation": value.Map{"broad_location": "ci", "targeted_tests": []any{value.Map{"path": "parser_test.go", "name": "TestParser"}}}, "skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 91}}}}, Request: "Save this CI profile", Source: "user:original", Quote: "Save this CI profile"}
	if err := storage.Write(input, value.Map{"action": "admit", "admission": a}); err != nil {
		t.Fatal(err)
	}
	call := func(op string, extra ...string) (value.Map, error) {
		t.Helper()
		var out, diag bytes.Buffer
		args := append([]string{op, "--repository", repo, "--directory", directory}, extra...)
		err := command(ctx, args, &out, &diag, loc)
		if err != nil {
			return nil, err
		}
		return value.Object(out.Bytes())
	}
	if _, err := call("config", "--input", input); err != nil {
		t.Fatal(err)
	}
	effective, err := call("config", "--skill", "dk-workflows:dk-ci")
	if err != nil || value.Int(value.Obj(effective["options"])["timeout_seconds"]) != 91 {
		t.Fatal(effective, err)
	}
	inventory, err := call("setup")
	if err != nil || inventory["complete"] != true || value.Obj(inventory["validation_profile"])["broad_location"] != "ci" || len(value.List(inventory["validation_recipes"])) != 1 {
		t.Fatal(inventory, err)
	}
	path, _ := (config.Loader{Locations: loc}).ScopePath(repo)
	before, _ := os.ReadFile(path)
	if _, err = call("setup"); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("fresh setup rewrote admitted state")
	}
	if err = storage.Write(path, value.Map{"schema_version": 2}); err != nil {
		t.Fatal(err)
	}
	partial, err := call("setup")
	if err != nil || partial["complete"] != false || partial["validation_profile"] != nil || len(value.List(partial["guidance"])) != 1 {
		t.Fatal(partial, err)
	}
}
func TestConfigurationPluginAdmissionConsumesOriginalRequestAndSetup(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	runtime := filepath.Join(t.TempDir(), "uninstalled")
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var diag bytes.Buffer
		err := pluginCommand(ctx, []string{"serve", "--runtime", runtime}, inR, outW, &diag, loc)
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
		case <-time.After(5 * time.Second):
			t.Error("plugin did not stop")
		}
		_ = outR.Close()
	})
	encoder, decoder := json.NewEncoder(inW), json.NewDecoder(outR)
	sequence := 0
	call := func(method string, params any) value.Map {
		t.Helper()
		sequence++
		if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "id": sequence, "method": method, "params": params}); err != nil {
			t.Fatal(err)
		}
		var reply value.Map
		if err := decoder.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if reply["error"] != nil {
			t.Fatal(reply)
		}
		return value.Obj(reply["result"])
	}
	call("initialize", value.Map{"protocolVersion": "2025-06-18"})
	if err := encoder.Encode(value.Map{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		t.Fatal(err)
	}
	invoke := func(name string, args any) value.Map {
		t.Helper()
		result := call("tools/call", value.Map{"name": name, "arguments": args})
		if result["isError"] == true {
			t.Fatal(result)
		}
		return value.Obj(result["structuredContent"])
	}
	launch := func(in plugin.Input) value.Map {
		t.Helper()
		accepted := invoke("start_workflow", in)
		for n := 0; n < 10; n++ {
			result := invoke("wait_workflow", value.Map{"id": accepted["id"], "wait_seconds": 1})
			if result["state"] != "running" && result["state"] != "queued" {
				return result
			}
		}
		t.Fatal("workflow stalled")
		return nil
	}
	request := "Save the CI timeout as 94 seconds"
	a := config.Admission{ID: "plugin-46", Domain: "settings", Expected: value.MustDigest(value.Map{}), Patch: value.Map{"skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 94}}}}, Request: request, Source: "user:original", Quote: request}
	result := launch(plugin.Input{Skill: "dk-workflows-go:dk-config", Request: request, Directory: directory, Inputs: value.Map{"action": "admit", "admission": a}})
	if result["state"] != "succeeded" {
		t.Fatal(result)
	}
	inspected := launch(plugin.Input{Skill: "dk-workflows-go:dk-config", Request: "Inspect saved timeout", Directory: directory, Inputs: value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"}})
	report := value.Obj(value.Obj(inspected["result"])["report"])
	if inspected["state"] != "succeeded" || value.Int(value.Obj(value.Obj(report["configuration"])["options"])["timeout_seconds"]) != 94 {
		t.Fatal(inspected)
	}
	setup := invoke("inspect_setup", value.Map{"directory": directory})
	if value.Obj(setup["setup"])["complete"] != true {
		t.Fatal(setup)
	}
	onboard := launch(plugin.Input{Skill: "dk-workflows-go:dk-repo-onboard", Request: "Inspect repository setup", Directory: directory})
	if onboard["state"] != "succeeded" {
		t.Fatal(onboard)
	}
	a.ID = "forged"
	a.Request = "A different request"
	a.Quote = a.Request
	rejected := launch(plugin.Input{Skill: "dk-workflows-go:dk-config", Request: request, Directory: directory, Inputs: value.Map{"action": "admit", "admission": a}})
	if rejected["state"] == "succeeded" {
		t.Fatal("changed source request admitted", rejected)
	}
	if _, err := os.Stat(runtime); !os.IsNotExist(err) {
		t.Fatal("deterministic admission touched provider runtime", err)
	}
	// Damaged private settings remain inspectable through the direct read tool.
	path, _ := (config.Loader{Locations: loc}).ScopePath("")
	if err := storage.Write(path, value.Map{"schema_version": 2}); err != nil {
		t.Fatal(err)
	}
	setup = invoke("inspect_setup", value.Map{"directory": directory})
	if value.Obj(setup["setup"])["complete"] != false {
		t.Fatal(setup)
	}
}
