package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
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
	t.Cleanup(cancel)
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	if _, err := tasks.Git(ctx, directory, "init"); err != nil {
		t.Fatal(err)
	}
	guidanceSentinel := "SETUP_GUIDANCE_TEXT_TRANSIENT_4691"
	if err := storage.Atomic(filepath.Join(directory, "AGENTS.md"), []byte(guidanceSentinel)); err != nil {
		t.Fatal(err)
	}
	runtime := filepath.Join(t.TempDir(), "uninstalled")
	encoder, decoder, _ := pluginTestSession(t, ctx, loc, runtime)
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
	a.Patch["extensions"] = value.Map{"foreign_large": json.Number("9007199254740993"), "repository_setup": value.Map{"version": 1}}
	result := launch(plugin.Input{Skill: "dk-workflows-go:dk-config", Request: request, Directory: directory, Inputs: value.Map{"action": "admit", "admission": a}})
	if result["state"] != "succeeded" {
		t.Fatal(result)
	}
	savedPath, _ := (config.Loader{Locations: loc}).ScopePath("")
	saved, err := storage.Read(savedPath)
	if err != nil || !value.Equal(value.Obj(saved["extensions"])["foreign_large"], json.Number("9007199254740993")) {
		t.Fatal("plugin rounded numeric settings", saved, err)
	}
	acceptedRoot, _ := loc.Path("tasks")
	accepted, err := storage.Read(filepath.Join(acceptedRoot, "plugin-runs", value.String(result["id"]), "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	acceptedPatch := value.Obj(value.Obj(value.Obj(value.Obj(accepted["input"])["inputs"])["admission"])["patch"])
	if !value.Equal(acceptedPatch, a.Patch) {
		t.Fatal("accepted plugin numeric patch changed", accepted)
	}
	sourceAdmission := a
	sourceAdmission.ID = "plugin-sources"
	canonicalDirectory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	sourceAdmission.Scope = "path:" + canonicalDirectory
	sourceAdmission.Domain = "instruction-sources"
	sourceAdmission.Expected = value.MustDigest(value.Map{})
	sourceAdmission.Patch = value.Map{"version": 1, "repository": "path:" + canonicalDirectory, "policy": value.Map{"mode": "all", "include": []any{}, "exclude": []any{}}}
	sourceResult := launch(plugin.Input{Skill: "dk-workflows-go:dk-config", Request: request, Directory: directory, Inputs: value.Map{"action": "admit", "admission": sourceAdmission}})
	if sourceResult["state"] != "succeeded" {
		t.Fatal("versioned source admission failed over MCP", sourceResult)
	}
	sourceAdmission.ID = "plugin-source-reset"
	sourceAdmission.Expected = value.MustDigest(sourceAdmission.Patch)
	sourceAdmission.Patch = value.Map{"version": 1, "repository": "path:" + canonicalDirectory, "policy": nil}
	resetResult := launch(plugin.Input{Skill: "dk-workflows-go:dk-config", Request: request, Directory: directory, Inputs: value.Map{"action": "admit", "admission": sourceAdmission}})
	if resetResult["state"] != "succeeded" {
		t.Fatal("MCP source reset failed", resetResult)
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
	private, err := storage.Read(savedPath)
	if err != nil {
		t.Fatal(err)
	}
	value.Obj(private["skill_defaults"])["example:unrelated"] = value.Map{"options": value.Map{"sensitive": "SETUP_SETTINGS_TEXT_TRANSIENT_4691"}}
	if err = storage.Write(savedPath, private); err != nil {
		t.Fatal(err)
	}
	onboard := launch(plugin.Input{Skill: "dk-workflows-go:dk-repo-onboard", Request: "Inspect repository setup", Directory: directory})
	if onboard["state"] != "succeeded" {
		t.Fatal(onboard)
	}
	if err := filepath.WalkDir(filepath.Join(acceptedRoot, "plugin-runs"), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(guidanceSentinel)) || bytes.Contains(b, []byte("SETUP_SETTINGS_TEXT_TRANSIENT_4691")) {
			return fmt.Errorf("expanded setup leaked into retained workflow file %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	live := invoke("inspect_setup", value.Map{"directory": directory})
	expanded, _ := value.Canonical(live)
	if !bytes.Contains(expanded, []byte(guidanceSentinel)) || !bytes.Contains(expanded, []byte("SETUP_SETTINGS_TEXT_TRANSIENT_4691")) {
		t.Fatal("live inventory lost inspectable expansion", live)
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

func TestConfigurationJSONVersionedAdmissionBoundaries(t *testing.T) {
	t.Parallel()
	for _, workflow := range []bool{false, true} {
		t.Run(map[bool]string{false: "cli", true: "workflow"}[workflow], func(t *testing.T) {
			t.Parallel()
			loc := storage.Locations{Home: t.TempDir()}
			directory := t.TempDir()
			repo := "github.com/o/r"
			input := filepath.Join(t.TempDir(), "request.json")
			call := func(a config.Admission) (value.Map, error) {
				t.Helper()
				raw := value.Map{"action": "admit", "admission": a}
				op := "config"
				args := []string{}
				if workflow {
					op = "run"
					raw = value.Map{"id": a.ID, "invocation": value.Map{"skill": "dk-workflows:dk-config", "instructions": a.Request}, "inputs": raw}
					args = append(args, "--runtime", filepath.Join(t.TempDir(), "uninstalled"))
				}
				if err := storage.Write(input, raw); err != nil {
					t.Fatal(err)
				}
				args = append([]string{op, "--repository", repo, "--directory", directory, "--input", input}, args...)
				var out, diag bytes.Buffer
				err := command(context.Background(), args, &out, &diag, loc)
				if err != nil {
					return nil, err
				}
				result, err := value.Object(out.Bytes())
				if workflow {
					result = value.Obj(value.Obj(result["report"])["configuration"])
				}
				return result, err
			}
			a := config.Admission{ID: "json-source", Scope: repo, Domain: "instruction-sources", Expected: value.MustDigest(value.Map{}), Request: "Save the exact versioned configuration", Source: "user:json", Quote: "exact versioned configuration", Patch: value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "custom", "include": []any{"CONTRIBUTING.md"}, "exclude": []any{}}}}
			invalid := a
			invalid.ID = "json-empty-source"
			invalid.Patch = value.Map{}
			if _, err := call(invalid); err == nil {
				t.Fatal("JSON empty source proposal accepted")
			}
			entries, err := os.ReadDir(loc.Home)
			if err != nil || len(entries) != 0 {
				t.Fatal("invalid JSON source proposal wrote private state", entries, err)
			}
			invalid.ID = "json-missing-policy"
			invalid.Patch = value.Map{"version": 1, "repository": repo, "polciy": value.Map{}}
			if _, err := call(invalid); err == nil {
				t.Fatal("JSON missing policy key became an explicit-null reset")
			}
			entries, err = os.ReadDir(loc.Home)
			if err != nil || len(entries) != 0 {
				t.Fatal("malformed JSON source envelope wrote private state", entries, err)
			}
			result, err := call(a)
			if err != nil {
				t.Fatal(err)
			}
			path := value.String(result["path"])
			saved, err := storage.Read(path)
			if err != nil || !value.Equal(saved, a.Patch) {
				t.Fatal("source envelope changed through JSON decoding", saved, err)
			}
			a.ID = "json-reset"
			a.Expected = value.MustDigest(saved)
			a.Patch = value.Map{"version": 1, "repository": repo, "policy": nil}
			if _, err = call(a); err != nil {
				t.Fatal("versioned reset failed", err)
			}
			invalid = a
			invalid.ID = "json-newer-source"
			invalid.Expected = value.MustDigest(a.Patch)
			invalid.Patch = value.Map{"version": 2, "repository": repo, "policy": nil}
			if _, err = call(invalid); err == nil {
				t.Fatal("unknown JSON source version accepted")
			}
			a.ID = "json-setup"
			a.Domain = "settings"
			a.Expected = value.MustDigest(value.Map{})
			a.Patch = value.Map{"extensions": value.Map{"foreign_large": json.Number("9007199254740993"), "repository_setup": value.Map{"version": 1, "environment": []any{}, "integrations": []any{}}}}
			result, err = call(a)
			if err != nil {
				t.Fatal(err)
			}
			path = value.String(result["path"])
			saved, err = storage.Read(path)
			if err != nil || !value.Equal(saved, a.Patch) {
				t.Fatal("integer precision or setup version lost", saved, err)
			}
			history, err := storage.Read(value.String(result["history"]))
			if err != nil || !value.Equal(value.Obj(history["request"])["patch"], a.Patch) || history["current"] != value.MustDigest(saved) {
				t.Fatal("numeric intent did not bind exact result", history, err)
			}
			before, _ := os.ReadFile(value.String(result["receipt"]))
			scopeBefore, _ := os.ReadFile(path)
			if _, err = call(a); err != nil {
				t.Fatal("exact JSON admission retry failed", err)
			}
			after, _ := os.ReadFile(value.String(result["receipt"]))
			scopeAfter, _ := os.ReadFile(path)
			if !bytes.Equal(before, after) || !bytes.Equal(scopeBefore, scopeAfter) {
				t.Fatal("exact retry mutated its intent/result")
			}
			a.ID = "json-newer"
			a.Expected = value.MustDigest(saved)
			value.Obj(value.Obj(a.Patch["extensions"])["repository_setup"])["version"] = 2
			if _, err = call(a); err == nil {
				t.Fatal("unknown setup version accepted")
			}
		})
	}
}

func TestConfigurationUpgradeBaselineCLI(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	input := filepath.Join(t.TempDir(), "upgrade.json")
	for _, action := range []string{"upgrade-check", "upgrade-start"} {
		if err := storage.Write(input, value.Map{"action": action}); err != nil {
			t.Fatal(err)
		}
		var out, diag bytes.Buffer
		if err := command(t.Context(), []string{"config", "--input", input, "--directory", directory}, &out, &diag, loc); err != nil {
			t.Fatal(err)
		}
		row, err := value.Object(out.Bytes())
		if err != nil || !value.Equal(row, value.Map{"status": "ready", "layout_revision": 1}) {
			t.Fatal(row, err)
		}
	}
	entries, err := os.ReadDir(loc.Home)
	if err != nil || len(entries) != 0 {
		t.Fatal("baseline check created state", entries, err)
	}
}

func TestSetupReportWithoutGuidance(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	var out, log bytes.Buffer
	if err := command(t.Context(), []string{"setup", "report", "--directory", dir, "--repository", "github.com/o/r"}, &out, &log, loc); err != nil {
		t.Fatal(err, log.String())
	}
	var report value.Map
	if err := json.Unmarshal(out.Bytes(), &report); err != nil || report["complete"] != true || value.List(report["rules"]) == nil || value.Obj(report["source_choice"])["saved"] != false {
		t.Fatal(err, report["gaps"])
	}
	if entries, err := os.ReadDir(loc.Home); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
