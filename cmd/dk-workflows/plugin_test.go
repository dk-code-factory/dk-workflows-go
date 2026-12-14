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

func TestPluginUsesExistingConfigurationAndBlocksMissingControllers(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	loader := config.Loader{Locations: loc}
	settings, err := loader.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(settings, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 77}}}}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(settings)
	checkout := t.TempDir()
	runtimeDir := filepath.Join(t.TempDir(), "not-installed")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var diag bytes.Buffer
		err := pluginCommand(ctx, []string{"serve", "--runtime", runtimeDir}, inR, outW, &diag, loc)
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
			t.Error("plugin did not stop")
		}
		_ = outR.Close()
	})
	encoder, decoder := json.NewEncoder(inW), json.NewDecoder(outR)
	call := func(id, method string, params any) value.Map {
		t.Helper()
		m := value.Map{"jsonrpc": "2.0", "method": method, "params": params}
		if id != "" {
			m["id"] = id
		}
		if err := encoder.Encode(m); err != nil {
			t.Fatal(err)
		}
		if id == "" {
			return nil
		}
		var reply value.Map
		if err := decoder.Decode(&reply); err != nil {
			t.Fatal(err)
		}
		if reply["error"] != nil {
			t.Fatal(reply)
		}
		if reply["id"] != id || reply["jsonrpc"] != "2.0" {
			t.Fatal("mismatched JSON-RPC response", reply)
		}
		return value.Obj(reply["result"])
	}
	call("init", "initialize", value.Map{"protocolVersion": "2025-06-18"})
	call("", "notifications/initialized", nil)
	requestNumber := 0
	invoke := func(name string, args any) value.Map {
		t.Helper()
		requestNumber++
		result := call("tool-"+strconv.Itoa(requestNumber), "tools/call", value.Map{"name": name, "arguments": args})
		if result["isError"] == true {
			t.Fatal(result)
		}
		return value.Obj(result["structuredContent"])
	}
	launch := func(in plugin.Input) value.Map {
		t.Helper()
		accepted := invoke("start_workflow", in)
		for n := 0; n < 15; n++ {
			result := invoke("wait_workflow", value.Map{"id": accepted["id"], "wait_seconds": 1})
			if result["state"] != "queued" && result["state"] != "running" {
				return result
			}
		}
		t.Fatal("workflow never finished")
		return nil
	}
	inspect := plugin.Input{Skill: "dk-workflows-go:dk-config", Request: "Show effective CI settings", Directory: checkout, ReuseContract: "fixture-external-runtime-contract", Inputs: value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"}}
	result := launch(inspect)
	if result["state"] != "succeeded" {
		t.Fatal(result)
	}
	report := value.Obj(value.Obj(result["result"])["report"])
	if value.Int(value.Obj(value.Obj(report["configuration"])["options"])["timeout_seconds"]) != 77 {
		t.Fatal("existing user configuration was not consumed", result)
	}
	after, _ := os.ReadFile(settings)
	if !bytes.Equal(before, after) {
		t.Fatal("reading configuration rewrote it")
	}
	blocked := launch(plugin.Input{Skill: "dk-workflows-go:dk-pr-publish", Request: "Publish this request", Directory: checkout})
	if blocked["state"] != "failed" || !strings.Contains(value.String(blocked["error"]), "deterministic handler required") {
		t.Fatal("missing controller did not block in Go", blocked)
	}
	if _, err = os.Stat(runtimeDir); !os.IsNotExist(err) {
		t.Fatal("read-only or blocked controller touched native runtime", err)
	}
	root, _ := loc.Path("tasks")
	request, err := storage.Read(filepath.Join(root, "plugin-runs", value.String(result["id"]), "request.json"))
	if err != nil || value.Obj(request["invocation"])["instructions"] != inspect.Request {
		t.Fatal("original request was not retained", request, err)
	}
	invocation, err := config.ParseInvocation(request["invocation"])
	if err != nil {
		t.Fatal(err)
	}
	invocation, err = loader.Configured(invocation, "", "")
	if err != nil {
		t.Fatal(err)
	}
	execution := value.MustDigest(value.Map{"runtime": runtimeDir, "provider": "codex", "model": "", "write": false, "reuse_contract": inspect.ReuseContract})
	control, err := storage.Read(filepath.Join(root, "plugin-runs", value.String(result["id"]), "control.json"))
	profile, err := config.DecodeValidationProfile(request["validation_profile"])
	if err != nil {
		t.Fatal(err)
	}
	expected := value.MustDigest(value.Map{"request": workflow.Request{ID: value.String(result["id"]), Invocation: invocation, Inputs: inspect.Inputs, ValidationProfile: profile}, "execution": execution})
	if err != nil || control["identity"] != expected {
		t.Fatal("original reuse contract did not reach execution admission", control, err)
	}
	if _, err = os.Stat(filepath.Join(root, "native-results")); !os.IsNotExist(err) {
		t.Fatal("blocked controller created native work", err)
	}
}

func TestPluginServeRejectsInvalidSetupWithoutStartingWork(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"serve", "--runtime", "relative"}, {"serve", "--provider", "unknown"}, {"serve", "--concurrency", "0"}, {"unknown"}} {
		var out, diag bytes.Buffer
		if err := pluginCommand(context.Background(), args, strings.NewReader(""), &out, &diag, storage.Locations{Home: t.TempDir()}); err == nil {
			t.Fatal("invalid setup admitted", args)
		}
		if out.Len() != 0 {
			t.Fatal("protocol output before validation")
		}
	}
}
