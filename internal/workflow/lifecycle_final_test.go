package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type finalCIFixture struct {
	native           *nativeContinuationFixture
	head, conclusion string
	attempt          int
	read             int
	observationPath  string
}

func newFinalCIFixture(t *testing.T, pending bool) *finalCIFixture {
	t.Helper()
	f := &finalCIFixture{native: newNativeContinuationFixture(t), head: strings.Repeat("a", 40), conclusion: "success", attempt: 1}
	f.native.completeAll = true
	options := ci.Options{Timeout: time.Hour}
	if pending {
		f.conclusion = "pending"
		options = ci.Options{Timeout: time.Second, Extension: time.Hour, Clock: func() time.Time { return time.Now().Add(-2 * time.Second) }}
	}
	o, err := ci.Open(f.native.loc, f.native.directory, "https://github.com/o/r/pull/1", f.head, options)
	if err != nil {
		t.Fatal(err)
	}
	f.observationPath = o.Path
	o.Close()
	return f
}
func (f *finalCIFixture) request() Request {
	r := lifecyclePlan(f.native.id)
	r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-commit-message"}, value.Map{"skill": "dk-workflows:dk-ci"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}}
	r.Inputs = value.Map{"task_dependencies": value.Map{"0": []any{}, "1": []any{"0"}, "2": []any{"1"}}}
	return r
}
func (f *finalCIFixture) run(ctx context.Context) (Outcome, error) {
	w := f.native.worker()
	e := &Engine{Config: f.native.loader, Repository: w.Repository, Lifecycle: f.native.control, Worker: w, Freshness: func(ctx context.Context, r Request) (tasks.Capture, error) {
		return w.ContinuationCapture(ctx, r, "fixture-external-runtime-contract")
	}}
	runtime := Runtime{Engine: e, Locations: f.native.loc, Directory: f.native.directory, Repository: w.Repository, PR: "https://github.com/o/r/pull/1", API: decisionAPI(func(_ context.Context, _, path string, _ value.Map) (any, error) {
		switch {
		case path == "repos/o/r/pulls/1":
			return handlerPull(f.head), nil
		case path == "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": f.head}}, nil
		case path == "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case strings.Contains(path, "/check-runs?"):
			f.read++
			status := "completed"
			if f.conclusion == "pending" {
				status = "in_progress"
			}
			return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 100 + f.attempt, "name": "required-test", "head_sha": f.head, "status": status, "conclusion": f.conclusion, "started_at": "2026-01-01T00:00:00Z", "html_url": fmt.Sprintf("https://github.com/o/r/actions/runs/100/attempts/%d", f.attempt)}}}, nil
		case strings.Contains(path, "/status?"):
			return value.Map{"total_count": 0, "statuses": []any{}}, nil
		default:
			return nil, fmt.Errorf("unexpected API path %s", path)
		}
	})}
	runtime.Bind()
	e.BeforeLeaf = func(_ context.Context, r Request) (Request, error) { f.native.prepared[r.ID]++; return r, nil }
	e.AfterLeaf = nil
	return e.Execute(ctx, f.request())
}
func (f *finalCIFixture) runner(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
	f.native.id = id
	var err error
	f.native.control, err = tasks.OpenWorkflow(f.native.loc, id, in.Directory)
	if err != nil {
		return nil, err
	}
	out, err := f.run(ctx)
	raw, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		return nil, errors.Join(err, marshalErr)
	}
	result, decodeErr := value.Object(raw)
	return result, errors.Join(err, decodeErr)
}
func finalManager(t *testing.T, loc storage.Locations, runner plugin.Runner) *plugin.Manager {
	t.Helper()
	m, err := plugin.New(context.Background(), loc, runner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return m
}
func finalWait(t *testing.T, m *plugin.Manager, id string) value.Map {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	row, err := m.Wait(ctx, id, 20*time.Second)
	if err != nil || row["state"] == "running" || row["state"] == "queued" {
		t.Fatal(row, err)
	}
	return row
}
func finalClose(t *testing.T, m *plugin.Manager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
func finalStart(t *testing.T, m *plugin.Manager, f *finalCIFixture) string {
	t.Helper()
	r := f.request()
	row, err := m.Start(context.Background(), plugin.Input{Skill: r.Invocation.Skill, Directory: f.native.directory, Options: r.Invocation.Options, Inputs: r.Inputs, ReuseContract: "fixture-external-runtime-contract"})
	if err != nil {
		t.Fatal(err)
	}
	return value.String(row["id"])
}
func retainedTask(t *testing.T, w *tasks.Workflow, id string) value.Map {
	t.Helper()
	m, err := storage.Read(filepath.Join(w.Root, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	return value.Obj(value.Obj(m["tasks"])[id])
}
func TestCIStablePollingReusesCompletedSDKDependentAcrossSessions(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"same checks", "terminal transport", "new attempt", "new head", "failed conclusion"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newFinalCIFixture(t, false)
			first := finalManager(t, f.native.loc, f.runner)
			id := finalStart(t, first, f)
			if row := finalWait(t, first, id); row["state"] != "succeeded" {
				t.Fatal(row)
			}
			finalClose(t, first)
			original := retainedTask(t, f.native.control, id+"/2")
			originalBytes, err := f.native.control.Outcome(original)
			if err != nil {
				t.Fatal(err)
			}
			initialCI := retainedTask(t, f.native.control, id+"/1")
			initialCIBytes, err := f.native.control.Outcome(initialCI)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "terminal transport" {
				path := filepath.Join(f.native.control.Root, "run.json")
				run, err := storage.Read(path)
				if err != nil {
					t.Fatal(err)
				}
				run["state"] = "running"
				delete(run, "result")
				if err = storage.Write(path, run); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "new attempt" {
				f.attempt++
			}
			if mode == "new head" {
				f.head = strings.Repeat("c", 40)
			}
			if mode == "failed conclusion" {
				f.conclusion = "failure"
			}
			second := finalManager(t, f.native.loc, f.runner)
			if _, err = second.Resume(context.Background(), id, tasks.Continuation{}); err != nil {
				t.Fatal(err)
			}
			row := finalWait(t, second, id)
			finalClose(t, second)
			stable := mode == "same checks" || mode == "terminal transport"
			if stable && row["state"] != "succeeded" {
				t.Fatal("poll timing invalidated completed native work", row)
			}
			if !stable && row["state"] == "succeeded" {
				t.Fatal("changed CI evidence erased from dependency identity", row)
			}
			// Each success requires a second live snapshot after optional learning.
			expectedReads := 4
			if mode == "failed conclusion" {
				expectedReads = 3
			}
			if f.read != expectedReads || f.native.calls[id+"/0"] != 1 || f.native.calls[id+"/2"] != 1 {
				t.Fatal("fresh CI missing or native work duplicated", f.read, f.native.calls)
			}
			after := retainedTask(t, f.native.control, id+"/2")
			if !value.Equal(original, after) {
				t.Fatal("dependent originals/allowances changed", original, after)
			}
			again, err := f.native.control.Outcome(after)
			if err != nil || string(again) != string(originalBytes) {
				t.Fatal("native original changed", err)
			}
			currentCIBytes, err := f.native.control.Outcome(retainedTask(t, f.native.control, id+"/1"))
			if err != nil {
				t.Fatal(err)
			}
			if stable && string(initialCIBytes) == string(currentCIBytes) {
				t.Fatal("actual observation timing did not change")
			}
			if raw, err := f.native.control.Outcome(initialCI); err != nil || string(raw) != string(initialCIBytes) {
				t.Fatal("historical CI outcome overwritten", err)
			}
		})
	}
}
func TestCIDependencyProjectionPreservesNativeFieldsAndAuthoritativeProof(t *testing.T) {
	t.Parallel()
	report := value.Map{"complete": true, "ci": value.Map{"head": strings.Repeat("a", 40), "checks": []any{value.Map{"run_id": 1, "attempt": 1, "conclusion": "success"}}, "exception_config": value.Map{"fingerprint": "policy1"}, "observation": value.Map{"elapsed_seconds": 1, "remaining_seconds": 10, "deadline": 99, "extensions": 1}}}
	base := Outcome{Complete: true, Report: report, LiveCheck: "ci"}
	changed := base
	changed.Report = value.Merge(report, value.Map{"ci": value.Map{"observation": value.Map{"elapsed_seconds": 2, "remaining_seconds": 9}}})
	before := value.MustDigest(report)
	if !value.Equal(dependencyOutcomes([]Outcome{base}), dependencyOutcomes([]Outcome{changed})) {
		t.Fatal("poll timing remained substantive")
	}
	if value.MustDigest(report) != before {
		t.Fatal("projection mutated original")
	}
	base.LiveCheck, changed.LiveCheck = "", ""
	if value.Equal(dependencyOutcomes([]Outcome{base}), dependencyOutcomes([]Outcome{changed})) {
		t.Fatal("native observation fields stripped")
	}
	base.LiveCheck = "ci"
	for name, ci := range map[string]value.Map{"head": {"head": strings.Repeat("b", 40)}, "attempt": {"checks": []any{value.Map{"run_id": 1, "attempt": 2, "conclusion": "success"}}}, "conclusion": {"checks": []any{value.Map{"run_id": 1, "attempt": 1, "conclusion": "failure"}}}, "policy": {"exception_config": value.Map{"fingerprint": "policy2"}}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			other := base
			other.Report = value.Merge(report, value.Map{"ci": ci})
			if value.Equal(dependencyOutcomes([]Outcome{base}), dependencyOutcomes([]Outcome{other})) {
				t.Fatal("authoritative proof removed")
			}
		})
	}
}

func TestInterruptedCIPendingResumesExistingWindowAcrossSessions(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"cancel", "process interruption"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newFinalCIFixture(t, true)
			first := finalManager(t, f.native.loc, f.runner)
			id := finalStart(t, first, f)
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			tick := time.NewTicker(5 * time.Millisecond)
			defer tick.Stop()
			var observed value.Map
		polling:
			for {
				m, err := storage.Read(f.observationPath)
				if err == nil && value.Obj(value.Obj(m["current"])["last_result"])["result"] == "pending" && value.Int(value.Obj(m["current"])["extensions"]) == 1 {
					observed = m
					break polling
				}
				select {
				case <-tick.C:
				case <-deadline.C:
					t.Fatal("actual CI did not persist its pending observation/extension")
				}
			}
			taskRoot, err := f.native.loc.Path("tasks")
			if err != nil {
				t.Fatal(err)
			}
			controlPath := filepath.Join(taskRoot, "plugin-runs", id, "control.json")
			activeControl, err := os.ReadFile(controlPath)
			if err != nil {
				t.Fatal(err)
			}
			runPath := filepath.Join(taskRoot, "plugin-runs", id, "run.json")
			activeRun, err := os.ReadFile(runPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = first.Cancel(id); err != nil {
				t.Fatal(err)
			}
			if row := finalWait(t, first, id); row["state"] != "canceled" {
				t.Fatal(row)
			}
			finalClose(t, first)
			if f.read != 1 || f.native.calls[id+"/0"] != 1 || f.native.calls[id+"/2"] != 0 {
				t.Fatal("unexpected native/poll work before stop", f.read, f.native.calls)
			}
			if mode == "process interruption" {
				// Restore the actual pre-cancellation bytes to represent a process that exits
				// while polling, before either terminal checkpoint/envelope write occurs.
				if err = storage.Atomic(controlPath, activeControl); err != nil {
					t.Fatal(err)
				}
				if err = storage.Atomic(runPath, activeRun); err != nil {
					t.Fatal(err)
				}
			}
			f.conclusion = "success"
			second := finalManager(t, f.native.loc, f.runner)
			if _, err = second.Resume(context.Background(), id, tasks.Continuation{}); err != nil {
				t.Fatal(err)
			}
			if row := finalWait(t, second, id); row["state"] != "succeeded" {
				t.Fatal("read-only CI remains permanently interrupted", row)
			}
			finalClose(t, second)
			// One interrupted pending read, then two matching successful reads.
			if f.read != 3 || f.native.calls[id+"/0"] != 1 || f.native.calls[id+"/2"] != 1 {
				t.Fatal("continuation duplicated native work or skipped observation", f.read, f.native.calls)
			}
			after, err := storage.Read(f.observationPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"started", "deadline", "window_seconds", "extension_seconds", "extensions", "events", "id", "attempts", "rerun"} {
				if !value.Equal(value.Obj(observed["current"])[key], value.Obj(after["current"])[key]) {
					t.Fatalf("observation %s reset: %v => %v", key, observed, after)
				}
			}
			if !value.Equal(observed["history"], after["history"]) {
				t.Fatal("observation history replaced")
			}
			row := retainedTask(t, f.native.control, id+"/1")
			if value.Int(row["retries"]) != 0 || row["retry_limit"] != nil || len(value.List(row["attempts"])) != 1 {
				t.Fatal("observation consumed/reset native retry allowances", row)
			}
			o, err := ci.Open(f.native.loc, f.native.directory, "https://github.com/o/r/pull/1", f.head, ci.Options{})
			if err != nil {
				t.Fatal("observation ownership leaked", err)
			}
			o.Close()
		})
	}
}

func TestMalformedLifecycleHistoryRefusesManagerResumeBeforeSDKPreparation(t *testing.T) {
	t.Parallel()
	cases := map[string]func(value.Map){
		"attempt object":       func(row value.Map) { row["attempts"] = value.Map{} },
		"attempt string":       func(row value.Map) { row["attempts"] = "damaged" },
		"attempt null":         func(row value.Map) { row["attempts"] = nil },
		"attempt scalar entry": func(row value.Map) { row["attempts"] = []any{"damaged"} },
		"attempt unknown state": func(row value.Map) {
			row["attempts"] = []any{value.Map{"state": "unrecognized", "result": row["result"]}}
		},
		"attempt missing result": func(row value.Map) { row["attempts"] = []any{value.Map{"state": "succeeded"}} },
		"attempt damaged original reference": func(row value.Map) {
			row["attempts"] = []any{value.Map{"state": "succeeded", "result": value.Map{"file": "unknown.json", "hash": "damaged"}}}
		},
		"negative ceiling":      func(row value.Map) { row["retry_limit"] = -1 },
		"fractional ceiling":    func(row value.Map) { row["retry_limit"] = 1.5 },
		"string ceiling":        func(row value.Map) { row["retry_limit"] = "1" },
		"boolean ceiling":       func(row value.Map) { row["retry_limit"] = true },
		"null ceiling":          func(row value.Map) { row["retry_limit"] = nil },
		"missing local ceiling": func(row value.Map) { delete(row, "retry_limit") },
		"valid lower ceiling":   func(value.Map) {},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newNativeContinuationFixture(t)
			runner := func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
				f.id = id
				var err error
				f.control, err = tasks.OpenWorkflow(f.loc, id, in.Directory)
				if err != nil {
					return nil, err
				}
				out, err := f.runContext(ctx)
				raw, marshalErr := json.Marshal(out)
				if marshalErr != nil {
					return nil, errors.Join(err, marshalErr)
				}
				result, decodeErr := value.Object(raw)
				return result, errors.Join(err, decodeErr)
			}
			first := finalManager(t, f.loc, runner)
			r := f.request()
			accepted, err := first.Start(context.Background(), plugin.Input{Skill: r.Invocation.Skill, Directory: f.directory, Options: r.Invocation.Options, Inputs: r.Inputs, ReuseContract: "fixture-external-runtime-contract"})
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(accepted["id"])
			if row := finalWait(t, first, id); row["state"] == "succeeded" {
				t.Fatal("fixture did not block", row)
			}
			finalClose(t, first)
			second := finalManager(t, f.loc, runner)
			if _, err = second.Resume(context.Background(), id, tasks.Continuation{Retry: true}); err != nil {
				t.Fatal(err)
			}
			if row := finalWait(t, second, id); row["state"] == "succeeded" {
				t.Fatal("fixture did not consume failed retry", row)
			}
			finalClose(t, second)
			path := filepath.Join(f.control.Root, "control.json")
			history, err := storage.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			failed := value.Obj(value.Obj(history["tasks"])[id+"/1"])
			if value.Int(failed["retries"]) != 1 || value.Int(failed["retry_limit"]) != 1 || len(value.List(failed["attempts"])) != 1 {
				t.Fatal("fixture lacks exhausted retained allowance", failed)
			}
			damage(failed)
			if err = storage.Write(path, history); err != nil {
				t.Fatal(err)
			}
			// Relaxing saved config must never raise the accepted task's retained ceiling.
			scope, err := f.loader.ScopePath("")
			if err != nil {
				t.Fatal(err)
			}
			settings, err := storage.Read(scope)
			if err != nil {
				t.Fatal(err)
			}
			value.Obj(settings["skill_defaults"])["dk-workflows:dk-pr-fix"] = value.Map{"options": value.Map{"limits": value.Map{"retries_per_task": 3}}}
			if err = storage.Write(scope, settings); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			runPath := filepath.Join(f.control.Root, "run.json")
			runBefore, err := os.ReadFile(runPath)
			if err != nil {
				t.Fatal(err)
			}
			counts, preparations := value.MustDigest(f.calls), value.MustDigest(f.prepared)
			third := finalManager(t, f.loc, runner)
			_, err = third.Resume(context.Background(), id, tasks.Continuation{Retry: true})
			if name == "valid lower ceiling" {
				if err != nil {
					t.Fatal(err)
				}
				if row := finalWait(t, third, id); row["state"] == "succeeded" {
					t.Fatal("relaxed configuration replenished exhausted allowance", row)
				}
				finalClose(t, third)
				if value.MustDigest(f.calls) != counts || !value.Equal(failed, retainedTask(t, f.control, id+"/1")) {
					t.Fatal("valid lower saved ceiling changed or native retry launched")
				}
			} else {
				if err == nil {
					t.Fatal("damaged task history queued")
				}
				after, readErr := os.ReadFile(path)
				if readErr != nil || string(after) != string(before) {
					t.Fatal("damaged control bytes overwritten", readErr)
				}
				runAfter, readErr := os.ReadFile(runPath)
				if readErr != nil || string(runAfter) != string(runBefore) {
					t.Fatal("rejected resume rewrote transport history", readErr)
				}
				if value.MustDigest(f.calls) != counts || value.MustDigest(f.prepared) != preparations {
					t.Fatal("damaged history reached native preparation/execution")
				}
			}
		})
	}
}
