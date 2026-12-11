package workflow

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/dkropachev/dk-workflows-go/internal/config"
	"github.com/dkropachev/dk-workflows-go/internal/storage"
	"github.com/dkropachev/dk-workflows-go/internal/tasks"
	"github.com/dkropachev/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestLeafReuseIdentityAndInvalidation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	if err := storage.Atomic(filepath.Join(dir, "source.go"), []byte("package source\n")); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "https://github.com/o/r/pull/1", "")
	if err != nil {
		t.Fatal(err)
	}
	worker := &SDKWorker{Provider: agents.Codex, Model: "gpt-pinned"}
	contract := "test-backend-tools-v1"
	definition := LeafDefinition{Store: store, Directory: dir, ReadOnly: true, Execution: func(r Request) (value.Map, error) {
		return worker.ExecutionIdentity(r, contract), nil
	}}
	request := Request{ID: "review", Invocation: config.Invocation{Instructions: "Review the supplied changes", Agent: value.Map{}}, Inputs: value.Map{"head": "head", "feedback": "unchanged"}}
	capture := func(r Request) tasks.Capture {
		t.Helper()
		spec, err := definition.Spec(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		c, err := tasks.CaptureSpec(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	original := capture(request)
	if !original.Cacheable {
		t.Fatal("explicit model and execution contract were not cacheable")
	}
	checkChanged := func(name string, mutate func(), restore func()) {
		t.Helper()
		mutate()
		c := capture(request)
		if original.Fingerprint == c.Fingerprint || original.Key != c.Key {
			t.Errorf("%s did not invalidate the same logical task", name)
		}
		restore()
	}
	checkChanged("model", func() { worker.Model = "gpt-another" }, func() { worker.Model = "gpt-pinned" })
	checkChanged("provider", func() { worker.Provider, worker.Model = agents.Claude, "explicit-model" }, func() { worker.Provider, worker.Model = agents.Codex, "gpt-pinned" })
	checkChanged("tools/backend contract", func() { contract = "test-backend-tools-v2" }, func() { contract = "test-backend-tools-v1" })
	checkChanged("effort", func() { request.Invocation.Agent["reasoning_effort"] = "high" }, func() { delete(request.Invocation.Agent, "reasoning_effort") })
	checkChanged("feedback", func() { request.Inputs["feedback"] = "new feedback" }, func() { request.Inputs["feedback"] = "unchanged" })
	checkChanged("source", func() { _ = storage.Atomic(filepath.Join(dir, "source.go"), []byte("package changed\n")) }, func() { _ = storage.Atomic(filepath.Join(dir, "source.go"), []byte("package source\n")) })
	checkChanged("prompt", func() { request.Invocation.Instructions += " Now inspect tests" }, func() { request.Invocation.Instructions = "Review the supplied changes" })
	worker.Model = ""
	if capture(request).Cacheable {
		t.Fatal("implicit default model authorized reuse")
	}
	worker.Model = "gpt-pinned"
	contract = ""
	if capture(request).Cacheable {
		t.Fatal("missing backend/tool contract authorized reuse")
	}
	definition.Execution = nil
	if capture(request).Cacheable {
		t.Fatal("unspecified execution identity authorized reuse")
	}
}

func TestExecutionIdentityUsesActualModelOverride(t *testing.T) {
	w := &SDKWorker{Provider: agents.Codex, Model: "gpt-default"}
	r := Request{Invocation: config.Invocation{Agent: value.Map{"model": "claude-explicit", "reasoning_effort": "high"}}}
	identity := w.ExecutionIdentity(r, "custom-backend-tools-v1")
	if identity["provider"] != "claude" || identity["model"] != "claude-explicit" || identity["effort"] != "high" {
		t.Fatal(identity)
	}
}
