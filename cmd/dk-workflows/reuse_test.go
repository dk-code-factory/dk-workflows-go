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

func TestTaskBatchCLI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	ctx := t.Context()
	resource := filepath.Join(dir, "resource")
	if err := storage.Atomic(resource, []byte("input")); err != nil {
		t.Fatal(err)
	}
	first := value.Map{"repository": "github.com/o/r", "pr": "https://github.com/o/r/pull/1", "task": value.Map{"id": "first", "instructions": "Inspect input"}, "skill": value.Map{"identity": "example:inspect", "resources": value.Map{"instructions": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true}
	second := value.Merge(first, value.Map{"task": value.Map{"id": "second"}})
	path := filepath.Join(dir, "batch.json")
	call := func() (value.Map, error) {
		var out, diagnostics bytes.Buffer
		if err := command(ctx, []string{"task", "start-batch", "--directory", dir, "--spec", path, "--run", "run", "--cycle", "cycle"}, &out, &diagnostics, loc); err != nil {
			return nil, err
		}
		return value.Object(out.Bytes())
	}
	for _, bad := range []value.Map{first, value.Merge(second, value.Map{"go_external_review": value.Map{}}), value.Merge(second, value.Map{"inputs": value.Map{"r": filepath.Join(dir, "missing")}})} {
		if err := storage.Write(path, value.Map{"specs": []any{first, bad}}); err != nil {
			t.Fatal(err)
		}
		if _, err := call(); err == nil {
			t.Fatal("accepted invalid batch")
		}
	}
	if err := storage.Write(path, value.Map{"specs": []any{first, second}}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"invoke", "recover_required"} {
		result, err := call()
		if err != nil || len(value.List(result["tasks"])) != 2 || len(value.List(result["unfinished"])) != 2 {
			t.Fatal(result, err)
		}
		for _, row := range value.List(result["tasks"]) {
			if value.Obj(row)["action"] != action {
				t.Fatal(row)
			}
		}
	}
}

func TestTaskOriginalChecklistCLI(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	repo, pr := "github.com/o/r", "https://github.com/o/r/pull/1"
	file := filepath.Join(dir, "resource")
	if err := storage.Atomic(file, []byte("initial")); err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"repository": repo, "pr": pr, "task": value.Map{"id": "first", "instructions": "Inspect input"}, "skill": value.Map{"identity": "example:inspect", "resources": value.Map{"instructions": file}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true, "checklist": value.Map{}}
	store, err := tasks.New(loc, repo, pr, dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := tasks.CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	start, err := store.Start(ctx, c, tasks.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	claim := value.String(value.Obj(start["claim"])["id"])
	if _, err = store.Finish(ctx, c, claim, []byte("done"), value.Map{"complete": true}, "complete"); err != nil {
		t.Fatal(err)
	}
	if err = storage.Atomic(file, []byte("changed")); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "input.json")
	call := func(sub string, request value.Map, flags ...string) value.Map {
		t.Helper()
		if err := storage.Write(input, request); err != nil {
			t.Fatal(err)
		}
		var out, diagnostics bytes.Buffer
		args := append([]string{"task", sub, "--repository", repo, "--pr", pr, "--directory", dir, "--input", input}, flags...)
		if err := command(ctx, args, &out, &diagnostics, loc); err != nil {
			t.Fatal(err, diagnostics.String())
		}
		r, err := value.Object(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	history := call("original", value.Map{"keys": []any{c.Key}})
	row := value.Obj(value.List(history["tasks"])[0])
	items := []any{}
	for _, raw := range value.List(value.Obj(row["checklist"])["items"]) {
		items = append(items, value.Map{"id": value.Obj(raw)["id"], "status": "completed", "evidence": []any{"original result"}})
	}
	done := call("check-original", value.Map{"complete": true, "checklist": items}, "--claim", claim, "--task-key", c.Key, "--expected", value.String(row["expected"]), "--round", value.String(row["round"]), "--original", input)
	if done["historical"] != true || done["current_coverage"] != false || done["action"] != "complete" {
		t.Fatal(done)
	}
}

func TestTaskProgressCLI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	repo, pr := "github.com/o/r", "https://github.com/o/r/pull/1"
	file := filepath.Join(dir, "input.json")
	if err := storage.Write(file, value.Map{"complete": true, "findings": []any{"finding"}}); err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"repository": repo, "pr": pr, "task": value.Map{"id": "task", "instructions": "Inspect input"}, "skill": value.Map{"identity": "example:inspect", "resources": value.Map{"instructions": file}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true}
	path := filepath.Join(dir, "spec.json")
	if err := storage.Write(path, spec); err != nil {
		t.Fatal(err)
	}
	call := func(sub string, args ...string) value.Map {
		t.Helper()
		var out, diagnostics bytes.Buffer
		flags := append([]string{"task", sub, "--repository", repo, "--pr", pr, "--directory", dir, "--run", "run"}, args...)
		if err := command(t.Context(), flags, &out, &diagnostics, loc); err != nil {
			t.Fatal(err, diagnostics.String())
		}
		r, err := value.Object(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	start := call("start", "--spec", path)
	claim := value.Obj(start["claim"])
	call("record", "--spec", path, "--claim", value.String(claim["id"]), "--progress", file, "--original", file, "--input", file)
	if summary := call("status"); len(value.List(summary["tasks"])) != 1 || value.Int(value.Obj(value.Obj(summary["runs"])["run"])["progress_count"]) != 1 {
		t.Fatal(summary)
	}
	if progress := call("progress"); len(value.List(progress["records"])) != 1 {
		t.Fatal(progress)
	}
	if got := call("result", "--task-key", value.String(claim["key"])); !value.Equal(got["findings"], []any{"finding"}) {
		t.Fatal(got)
	}
}

func TestTaskPrepareAndResumeCLI(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	repo, pr := "github.com/o/r", "https://github.com/o/r/pull/1"
	resource := filepath.Join(dir, "resource")
	if err := storage.Atomic(resource, []byte("input")); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "request.json")
	call := func(sub string, request value.Map, extra ...string) value.Map {
		t.Helper()
		if err := storage.Write(input, request); err != nil {
			t.Fatal(err)
		}
		flags := append([]string{"task", sub, "--repository", repo, "--pr", pr, "--directory", dir, "--input", input}, extra...)
		var out, diagnostics bytes.Buffer
		if err := command(t.Context(), flags, &out, &diagnostics, loc); err != nil {
			t.Fatal(err, diagnostics.String())
		}
		result, err := value.Object(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	definition := value.Map{"skill_identity": "example:inspect", "resources": value.Map{"input": resource}, "responsibility": "inspect", "assigned_instructions": "Read input", "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "governing_inputs_complete": true}
	request := value.Map{"tasks": []any{value.Map{"definition": definition}}, "run": "run", "cycle": "one"}
	prepared := call("prepare", request, "--compact")
	row := value.Obj(value.List(prepared["tasks"])[0])
	key := value.String(row["key"])
	id := value.String(value.Obj(row["claim"])["id"])
	if got := call("saved-spec", value.Map{}, "--task-key", key); !value.Equal(got, row["assignment"]) {
		t.Fatal(got)
	}
	pending := call("finish", value.Map{"complete": true}, "--task-key", key, "--claim", id, "--original", input)
	if pending["action"] != "recheck" || !value.Equal(pending["assignment"], row["assignment"]) {
		t.Fatal(pending)
	}
	items := []any{}
	for _, raw := range value.List(value.Obj(pending["checklist"])["items"]) {
		items = append(items, value.Map{"id": value.Obj(raw)["id"], "status": "completed", "evidence": []any{resource}})
	}
	compact := call("prepare", request, "--compact")
	if current := value.Obj(value.List(compact["tasks"])[0]); current["assignment"] != nil || current["round"] != pending["round"] {
		t.Fatal(current)
	}
	call("finish", value.Map{"complete": true, "checklist": items}, "--task-key", key, "--claim", id, "--round", value.String(pending["round"]), "--original", input)
	resumed := call("resume", value.Map{"keys": []any{key}}, "--run", "run")
	if got := value.Obj(value.List(resumed["tasks"])[0]); got["reusable"] != true {
		t.Fatal(got)
	}
}

func TestProseCommand(t *testing.T) {
	t.Parallel()
	ctx, dir := t.Context(), t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	git := func(args ...string) string {
		t.Helper()
		out, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return string(bytes.TrimSpace(out))
	}
	git("init", "-q")
	git("-c", "user.name=Fixture", "-c", "user.email=test@example.org", "commit", "--no-gpg-sign", "--allow-empty", "-qm", "base")
	head := git("rev-parse", "HEAD")
	input := filepath.Join(dir, "input.json")
	resource := filepath.Join(dir, "resource")
	if err := storage.Atomic(resource, []byte("Review prose")); err != nil {
		t.Fatal(err)
	}
	d := value.Map{"skill_identity": "example:inspect", "resources": value.Map{"skill": resource}, "assigned_instructions": "Read prose", "responsibility": "prose", "inputs": value.Map{}, "instructions": value.Map{}, "options": value.Map{}, "governing_inputs_complete": true, "git": value.Map{"checkout": dir, "target": head, "base": head, "head": head}}
	if err := storage.Write(input, value.Map{"definition": d}); err != nil {
		t.Fatal(err)
	}
	call := func(sub string, ok bool, args ...string) value.Map {
		t.Helper()
		var out, log bytes.Buffer
		flags := append([]string{"task", sub, "--pr", "https://github.com/o/r/pull/1", "--repository", "github.com/o/r"}, args...)
		err := command(ctx, flags, &out, &log, loc)
		if (err == nil) != ok {
			t.Fatalf("command %v: %v %s", flags, err, log.String())
		}
		if !ok {
			return nil
		}
		got, err := value.Object(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	call("prose", false, "--descriptor", input, "--head", head)
	call("prose", false, "--key", "missing")
	call("prose", false, "--key", "missing", "--head", head)
	first := call("prose", true, "--descriptor", input, "--checkout", dir)
	if first["mode"] != "full" {
		t.Fatal(first)
	}
	if err := storage.Write(input, first["request"]); err != nil {
		t.Fatal(err)
	}
	batch := call("prepare", true, "--input", input, "--directory", dir)
	row := value.Obj(value.List(batch["tasks"])[0])
	key := value.String(row["key"])
	call("prose", false, "--descriptor", input, "--key", key, "--head", head)
	saved := call("prose", true, "--key", key, "--head", head, "--checkout", dir)
	if saved["action"] != "recover_required" || saved["key"] != key || !value.Equal(saved["claim"], row["claim"]) {
		t.Fatal(saved)
	}
}
