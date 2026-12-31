package main

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestTaskStartFreshFlagReachesRetainedStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	resource := filepath.Join(dir, "instructions")
	if err := storage.Atomic(resource, []byte("Inspect pinned input")); err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"repository": "github.com/o/r", "pr": "https://github.com/o/r/pull/1", "task": value.Map{"id": "inspect-input", "instructions": "Inspect supplied input"}, "skill": value.Map{"identity": "example:inspect", "resources": value.Map{"instructions": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true}
	path := filepath.Join(dir, "spec.json")
	if err := storage.Write(path, spec); err != nil {
		t.Fatal(err)
	}
	capture, err := tasks.CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(loc, "github.com/o/r", "https://github.com/o/r/pull/1", dir)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Start(ctx, capture, tasks.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Finish(ctx, capture, value.String(value.Obj(first["claim"])["id"]), []byte("original"), value.Map{"complete": true, "findings": []any{}}, "complete"); err != nil {
		t.Fatal(err)
	}
	for _, fresh := range []bool{false, true} {
		args := []string{"task", "start", "--spec", path, "--directory", dir}
		expect := "reuse"
		if fresh {
			args = append(args, "--fresh")
			expect = "invoke"
		}
		var out, diagnostics bytes.Buffer
		if err := command(ctx, args, &out, &diagnostics, loc); err != nil {
			t.Fatal(err, diagnostics.String())
		}
		got, err := value.Object(out.Bytes())
		if err != nil || got["action"] != expect {
			t.Fatalf("fresh=%v: %v %v", fresh, got, err)
		}
	}
}

func taskCLI(t *testing.T, options value.Map, checks bool) func(string, ...string) value.Map {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	resource := filepath.Join(dir, "instructions")
	if err := storage.Atomic(resource, []byte("Inspect pinned input")); err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"repository": "github.com/o/r", "pr": "https://github.com/o/r/pull/1", "task": value.Map{"id": "inspect-input", "instructions": "Inspect supplied input"}, "skill": value.Map{"identity": "example:inspect", "resources": value.Map{"instructions": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": options, "cacheable": true, "governing_inputs_complete": true}
	if checks {
		spec["checklist"] = value.Map{}
	}
	path := filepath.Join(dir, "spec.json")
	if err := storage.Write(path, spec); err != nil {
		t.Fatal(err)
	}
	call := func(sub string, args ...string) value.Map {
		t.Helper()
		var out, diagnostics bytes.Buffer
		flags := append([]string{"task", sub, "--spec", path, "--directory", dir}, args...)
		if err := command(t.Context(), flags, &out, &diagnostics, loc); err != nil {
			t.Fatal(err, diagnostics.String())
		}
		got, err := value.Object(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	return call
}

func TestTaskChecklistCLI(t *testing.T) {
	t.Parallel()
	call := taskCLI(t, value.Map{}, true)
	started := call("start")
	claim := value.String(value.Obj(started["claim"])["id"])
	input := filepath.Join(t.TempDir(), "input.json")
	if err := storage.Write(input, value.Map{"complete": true}); err != nil {
		t.Fatal(err)
	}
	pending := call("record", "--claim", claim, "--input", input, "--original", input)
	if pending["action"] != "recheck" || call("inspect")["reason"] != "checklist_pending" {
		t.Fatal(pending)
	}
	items := []any{}
	for _, item := range value.List(value.Obj(pending["checklist"])["items"]) {
		items = append(items, value.Map{"id": value.Obj(item)["id"], "status": "completed", "evidence": []any{"instructions"}})
	}
	if err := storage.Write(input, value.Map{"complete": true, "checklist": items}); err != nil {
		t.Fatal(err)
	}
	done := call("check", "--claim", claim, "--round", value.String(pending["round"]), "--input", input, "--original", input)
	if done["action"] != "complete" || call("inspect")["checklist_complete"] != true || call("start")["action"] != "reuse" {
		t.Fatal(done)
	}
}

func TestTaskBudgetCLI(t *testing.T) {
	t.Parallel()
	call := taskCLI(t, value.Map{"process_limits": value.Map{"review_cycles": 1}}, false)
	start := call("start", "--run", "review", "--cycle", "one")
	input := filepath.Join(t.TempDir(), "continuation.json")
	if err := storage.Write(input, value.Map{"authorization": "Allow one additional cycle", "request_id": "msg-101", "source": "chat", "cycles": 1}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"continued", "reuse"} {
		reply := call("continue", "--run", "review", "--input", input)
		if reply["action"] != want || value.Int(value.Obj(reply["review_budget"])["limit"]) != 2 {
			t.Fatal(reply)
		}
	}
	current := call("start", "--run", "review", "--cycle", "one")
	if current["action"] != "recover_required" || !value.Equal(start["claim"], current["unfinished"]) {
		t.Fatal(current)
	}
}

func TestTaskHookCLI(t *testing.T) {
	t.Parallel()
	occurrence := value.Map{"run": "run", "phase": "before_cycle", "cycle": "one", "process": "pr-fix"}
	phase := value.Map{"occurrence": occurrence, "hooks": []any{"audit"}}
	call := taskCLI(t, value.Map{"hook_phase": phase, "cycle_hook": value.Merge(occurrence, value.Map{"index": 0})}, false)
	start := call("start", "--run", "run")
	claim := value.String(value.Obj(start["claim"])["id"])
	snapshot := value.String(call("inspect")["hook_snapshot"])
	if snapshot != value.MustDigest(phase) {
		t.Fatal(snapshot)
	}
	request := filepath.Join(t.TempDir(), "recovery.json")
	if err := storage.Write(request, value.Map{"reason": "Confirmed stopped hook and reconciled output"}); err != nil {
		t.Fatal(err)
	}
	if got := call("invalidate", "--recover", claim, "--input", request); len(value.List(got["invalidated"])) != 1 {
		t.Fatal(got)
	}
	empty := value.Merge(phase, value.Map{"hooks": []any{}})
	if err := storage.Write(request, value.Map{"phase": empty, "expected": snapshot, "reason": "Removed hook"}); err != nil {
		t.Fatal(err)
	}
	if got := call("reconcile-hooks", "--input", request); got["snapshot"] != value.MustDigest(empty) {
		t.Fatal(got)
	}
}

func TestTaskReassessmentCLI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	source := filepath.Join(dir, "source.json")
	artifact := value.Map{"id": "one", "source": "message", "instruction": "reassess", "origin": "user", "skill": "dk-workflows:dk-pr-review-alternatives"}
	request := filepath.Join(dir, "request.json")
	spec := value.Map{"repository": "github.com/o/r", "pr": "https://github.com/o/r/pull/1", "task": value.Map{"id": "alternatives-assessment-fix-review", "instructions": "Check scope"}, "skill": value.Map{"identity": "example:inspect", "resources": value.Map{"instructions": source}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{"alternatives": value.Map{"owner": "dk-workflows:dk-pr-fix", "stage": "assessment"}}, "cacheable": true, "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": false}}
	path := filepath.Join(dir, "spec.json")
	for file, row := range map[string]value.Map{source: artifact, request: {"request_id": "one", "source": source, "authorization": "reassess"}, path: spec} {
		if err := storage.Write(file, row); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	s, err := tasks.New(loc, "github.com/o/r", "https://github.com/o/r/pull/1", dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := tasks.CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	start, err := s.Start(ctx, c, tasks.StartOptions{Run: "run", Cycle: "one"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Finish(ctx, c, value.String(value.Obj(start["claim"])["id"]), []byte("done"), value.Map{"complete": true}, "complete"); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics bytes.Buffer
	if err = command(ctx, []string{"task", "reassess", "--spec", path, "--input", request, "--directory", dir}, &out, &diagnostics, loc); err != nil {
		t.Fatal(err, diagnostics.String())
	}
	bound, err := value.Object(out.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	next, err := tasks.CaptureSpec(ctx, bound)
	if err != nil || next.Key != c.Key || next.Fingerprint == c.Fingerprint {
		t.Fatal(err)
	}
	if r, err := s.Start(ctx, next, tasks.StartOptions{Run: "run", Cycle: "two"}); err != nil || r["action"] != "invoke" {
		t.Fatal(r, err)
	}
}

func TestTaskBindCLI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	ctx := t.Context()
	resource := filepath.Join(dir, "AGENTS.md")
	if err := storage.Atomic(resource, []byte("selected")); err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"repository": "github.com/o/r", "pr": "https://github.com/o/r/pull/1", "task": value.Map{"id": "inspect", "instructions": "Inspect supplied input"}, "skill": value.Map{"identity": "example:inspect", "resources": value.Map{"rules": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true}
	path := filepath.Join(dir, "spec.json")
	if err := storage.Write(path, spec); err != nil {
		t.Fatal(err)
	}
	call := func(sub string) (value.Map, error) {
		var out, diagnostics bytes.Buffer
		if err := command(ctx, []string{"task", sub, "--directory", dir, "--spec", path}, &out, &diagnostics, loc); err != nil {
			return nil, err
		}
		return value.Object(out.Bytes())
	}
	if _, err := call("start"); err == nil {
		t.Fatal("started unbound task")
	}
	bound, err := call("bind")
	if err != nil || !value.Text(value.Obj(bound["instruction_policy"])["fingerprint"]) {
		t.Fatal(bound, err)
	}
	if err = storage.Write(path, bound); err != nil {
		t.Fatal(err)
	}
	if got, err := call("start"); err != nil || got["action"] != "invoke" {
		t.Fatal(got, err)
	}
	if err = storage.Atomic(resource, []byte("changed")); err != nil {
		t.Fatal(err)
	}
	if _, err = call("start"); err == nil {
		t.Fatal("resumed stale task")
	}
}
