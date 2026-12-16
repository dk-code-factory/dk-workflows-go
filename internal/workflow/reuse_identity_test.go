package workflow

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestLeafReuseIdentityAndInvalidation(t *testing.T) {
	t.Parallel()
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
	request := Request{ID: "review", Role: "reviewer", Invocation: config.Invocation{Instructions: "Review the supplied changes", Agent: value.Map{}}, Inputs: value.Map{"head": "head", "feedback": "unchanged"}}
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
	publicSpec, err := definition.Spec(ctx, request)
	executable, executableErr := os.Executable()
	if err != nil || executableErr != nil || value.Obj(value.Obj(publicSpec["skill"])["resources"])["go_runtime"] != executable {
		t.Fatal("public definition lost actual executable capture", err, executableErr)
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
	checkChanged("role", func() { request.Role = "verifier" }, func() { request.Role = "reviewer" })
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
	t.Parallel()
	w := &SDKWorker{Provider: agents.Codex, Model: "gpt-default"}
	r := Request{Invocation: config.Invocation{Agent: value.Map{"model": "claude-explicit", "reasoning_effort": "high"}}}
	identity := w.ExecutionIdentity(r, "custom-backend-tools-v1")
	if identity["provider"] != "claude" || identity["model"] != "claude-explicit" || identity["effort"] != "high" {
		t.Fatal(identity)
	}
}

func TestIgnoredInputsDisableWarmReuseWithoutRetainingContents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	if err := storage.Atomic(filepath.Join(dir, ".gitignore"), []byte("ignored/\n")); err != nil {
		t.Fatal(err)
	}
	managed, calls := retainedFixture(t)
	worker := &SDKWorker{Model: "gpt-pinned"}
	definition := LeafDefinition{Store: managed.Store, Directory: dir, ReadOnly: true, Execution: func(r Request) (value.Map, error) {
		return worker.ExecutionIdentity(r, "test-all-external-inputs-v1"), nil
	}}
	managed.Spec = definition.Spec
	request := Request{ID: "review", Role: "reviewer", Invocation: config.Invocation{Instructions: "Review source"}}
	if out, err := managed.Execute(ctx, request); err != nil || out.Reused || !out.Complete {
		t.Fatalf("cold result: %+v %v", out, err)
	}
	if out, err := managed.Execute(ctx, request); err != nil || !out.Reused || *calls != 1 {
		t.Fatalf("warm result: %+v %v calls=%d", out, err, *calls)
	}
	secret := "ignored input must not enter retained capture"
	if err := storage.Atomic(filepath.Join(dir, "ignored", "local.conf"), []byte(secret)); err != nil {
		t.Fatal(err)
	}
	spec, err := definition.Spec(ctx, request)
	if err != nil || spec["cacheable"] != false {
		t.Fatalf("ignored input authorized reuse: %v %v", spec, err)
	}
	assignment, err := storage.Read(value.String(value.Obj(spec["inputs"])["assignment"]))
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := value.Canonical(assignment)
	if err != nil || strings.Contains(string(bytes), secret) || assignment["uncaptured_ignored_inputs"] != true {
		t.Fatalf("ignored content leaked or guard absent: %v", err)
	}
	for want := 2; want <= 3; want++ {
		if out, err := managed.Execute(ctx, request); err != nil || out.Reused || *calls != want {
			t.Fatalf("ignored input reused: %+v %v calls=%d", out, err, *calls)
		}
	}
}

func TestUnreadableDirectoryCannotAuthorizeReuse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	blocked := filepath.Join(dir, "unreadable")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(blocked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
	if _, err := os.ReadDir(blocked); err == nil {
		t.Skip("current OS user can traverse directories without read permissions")
	}
	managed, _ := retainedFixture(t)
	definition := LeafDefinition{Store: managed.Store, Directory: dir, ReadOnly: true, Execution: func(r Request) (value.Map, error) {
		return (&SDKWorker{Model: "gpt-pinned"}).ExecutionIdentity(r, "test-all-inputs-v1"), nil
	}}
	if _, err := definition.Spec(context.Background(), Request{ID: "review", Role: "reviewer"}); err == nil {
		t.Fatal("unreadable input directory authorized complete cache capture")
	}
}
