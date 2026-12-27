package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func nativeEntry(t *testing.T, f *lifecycleFixture, slot string) value.Map {
	t.Helper()
	manifest, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range value.Obj(manifest["entries"]) {
		entry := value.Obj(raw)
		if value.Obj(value.Obj(entry["components"])["task"])["id"] == f.id+"/"+slot {
			return entry
		}
	}
	t.Fatal("native entry missing", slot)
	return nil
}
func obstructOutcomePersistence(root string) error {
	path := filepath.Join(root, "outcomes")
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		if err = os.Rename(path, path+".retained"); err != nil {
			return err
		}
	}
	return storage.Atomic(path, []byte("fixture persistence interruption"))
}
func restoreOutcomePersistence(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "outcomes")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".retained"); err == nil {
		if err = os.Rename(path+".retained", path); err != nil {
			t.Fatal(err)
		}
	}
}
func crashBeforeNativeStart(f *lifecycleFixture) {
	f.configure = func(_ *Engine, managed *ManagedWorker) {
		original := managed.Spec
		captures := 0
		managed.Spec = func(ctx context.Context, r Request) (value.Map, error) {
			if r.ID == f.id+"/0" {
				captures++
				if captures == 2 {
					if err := obstructOutcomePersistence(f.control.Root); err != nil {
						return nil, err
					}
					return nil, errors.New("fixture interruption before Store.Start")
				}
			}
			return original(ctx, r)
		}
	}
}
func TestLifecycleResumeBeforeNativeAdmissionPreservesAuthorization(t *testing.T) {
	t.Parallel()
	for _, retry := range []bool{false, true} {
		t.Run(map[bool]string{false: "initial admission", true: "authorized retry"}[retry], func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			if retry {
				f.firstFailure = true
				if _, err := f.run(tasks.Continuation{}); err == nil {
					t.Fatal("expected original failed attempt")
				}
				if err := f.control.Resume(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			crashBeforeNativeStart(f)
			if _, err := f.run(tasks.Continuation{Retry: retry}); err == nil {
				t.Fatal("fixture did not interrupt before native admission")
			}
			restoreOutcomePersistence(t, f.control.Root)
			before, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			if retry && f.counts[f.id+"/0"] != 1 || !retry && f.counts[f.id+"/0"] != 0 {
				t.Fatal("pre-admission boundary launched native work", f.counts)
			}
			f.firstFailure = false
			f.configure = nil
			out, err := f.resume(t, tasks.Continuation{})
			if err == nil || !lifecycleTasks(t, out)[0].Complete {
				t.Fatal(out, err)
			}
			entry := nativeEntry(t, f, "0")
			want := 1
			if retry {
				want = 2
			}
			if f.counts[f.id+"/0"] != want || len(value.List(entry["attempts"])) != want {
				t.Fatal("resume duplicated admission", f.counts, entry)
			}
			after, readErr := f.store.Read()
			if readErr != nil {
				t.Fatal(readErr)
			}
			run := value.Obj(value.Obj(after["runs"])[f.id])
			key := f.id + ":" + value.String(entry["key"])
			if retry {
				if value.Int(value.Obj(run["retries"])[key]) != 1 {
					t.Fatal("authorized retry was lost or replenished", run)
				}
			} else if len(value.Obj(run["retries"])) != 0 {
				t.Fatal("initial admission consumed retry", run)
			}
			if retry && len(value.List(value.Obj(value.Obj(before["runs"])[f.id])["cycles"])) != len(value.List(run["cycles"])) {
				t.Fatal("resume renewed cycle", before, after)
			}
		})
	}
}

func obstructLifecycleOutcome(t *testing.T, f *lifecycleFixture) {
	t.Helper()
	f.configure = func(_ *Engine, managed *ManagedWorker) {
		native := managed.Worker
		managed.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			out, err := native.Execute(ctx, r)
			if r.ID == f.id+"/0" {
				if writeErr := obstructOutcomePersistence(f.control.Root); writeErr != nil {
					t.Fatal(writeErr)
				}
			}
			return out, err
		})
	}
}
func TestLifecycleReconcilesNativeTerminalWriteGap(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		t.Run(map[bool]string{false: "terminal success", true: "terminal failure"}[failed], func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.firstFailure = failed
			obstructLifecycleOutcome(t, f)
			if _, err := f.run(tasks.Continuation{}); err == nil {
				t.Fatal("expected checkpoint persistence failure")
			}
			entry := nativeEntry(t, f, "0")
			original, err := f.store.Saved(entry)
			if err != nil {
				t.Fatal(err)
			}
			if entry["claim"] != nil || failed && original["status"] != "failed" || !failed && original["status"] != "complete" {
				t.Fatal("not the native terminal boundary", entry, original)
			}
			before, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			control, err := storage.Read(filepath.Join(f.control.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			row := value.Obj(value.Obj(control["tasks"])[f.id+"/0"])
			if row["state"] != "running" || row["native_claim"] != original["claim"] {
				t.Fatal("native ownership was not retained before execution", row, original)
			}
			restoreOutcomePersistence(t, f.control.Root)
			f.configure = nil
			out, err := f.resume(t, tasks.Continuation{})
			first := lifecycleTasks(t, out)[0]
			if err == nil || first.Complete == failed || !first.Reused || f.counts[f.id+"/0"] != 1 {
				t.Fatal("terminal reconciliation replayed or lost work", out, err, f.counts)
			}
			after, err := f.store.Read()
			if err != nil || !value.Equal(before, after) {
				t.Fatal("terminal reconciliation consumed native allowance", before, after, err)
			}
			if failed {
				f.firstFailure = false
				out, err = f.resume(t, tasks.Continuation{Retry: true})
				if err == nil || !lifecycleTasks(t, out)[0].Complete || f.counts[f.id+"/0"] != 2 {
					t.Fatal("reconciled failure cannot use its retained retry", out, err, f.counts)
				}
			}
		})
	}
}

func TestLifecycleMissingEvidenceAfterNativeAdmissionNeverReplays(t *testing.T) {
	t.Parallel()
	for _, uncertain := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing terminal original", true: "missing uncertain manifest"}[uncertain], func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.firstFailure = uncertain
			f.uncertain = uncertain
			obstructLifecycleOutcome(t, f)
			if _, err := f.run(tasks.Continuation{}); err == nil {
				t.Fatal("expected interruption")
			}
			if uncertain {
				if err := os.Remove(f.store.Manifest()); err != nil {
					t.Fatal(err)
				}
			} else {
				entry := nativeEntry(t, f, "0")
				if err := os.Remove(filepath.Join(f.store.Root, "results", value.String(value.Obj(entry["result"])["file"]))); err != nil {
					t.Fatal(err)
				}
			}
			restoreOutcomePersistence(t, f.control.Root)
			f.configure = nil
			out, err := f.resume(t, tasks.Continuation{Retry: true})
			if err == nil || lifecycleTasks(t, out)[0].Complete || f.counts[f.id+"/0"] != 1 {
				t.Fatal("absence after native admission authorized replay", out, err, f.counts)
			}
		})
	}
}

func TestLifecycleManagedPlanKeepsDeterministicControllerIdentity(t *testing.T) {
	t.Parallel()
	for _, blocked := range []bool{false, true} {
		t.Run(map[bool]string{false: "completed configuration inspection", true: "retry feedback read"}[blocked], func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			calls := 0
			skill := "dk-workflows:dk-config"
			if blocked {
				skill = "dk-workflows:dk-pr-feedback-read"
			}
			f.requestOverride = func(r Request) Request {
				r.Invocation.Options["tasks"] = []any{value.Map{"skill": skill}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}}
				r.Inputs = value.Merge(r.Inputs, value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"})
				return r
			}
			f.configure = func(e *Engine, _ *ManagedWorker) {
				e.Repository = "github.com/o/r"
				runtime := Runtime{Engine: e, Locations: f.loc, Directory: f.directory, Repository: e.Repository, PR: value.String(f.store.Subject["pr"]), API: decisionAPI(func(context.Context, string, string, value.Map) (any, error) {
					return nil, errors.New("fixture feedback API unavailable")
				})}
				runtime.Bind()
				e.BeforeLeaf = nil
				e.AfterLeaf = nil
				handler := e.Handlers[skill]
				e.Handlers[skill] = func(ctx context.Context, r Request) (Outcome, error) { calls++; return handler(ctx, r) }
			}
			out, err := f.run(tasks.Continuation{})
			if err == nil || lifecycleTasks(t, out)[0].Complete == blocked || calls != 1 {
				t.Fatal(out, err, calls)
			}
			out, err = f.resume(t, tasks.Continuation{Retry: blocked})
			first := lifecycleTasks(t, out)[0]
			if err == nil || strings.Contains(first.Error, "managed checkpoint") || strings.Contains(first.Error, "managed task") {
				t.Fatal("controller was assigned native state", out, err)
			}
			if blocked && (calls != 2 || !strings.Contains(first.Error, "fixture feedback API unavailable")) || !blocked && (calls != 1 || !first.Reused || !first.Complete) {
				t.Fatal(out, err, calls)
			}
		})
	}
}

func TestLifecycleNonPRCaptureIncludesReadableCacheDirectories(t *testing.T) {
	t.Parallel()
	for _, directory := range []string{".pytest_cache", "__pycache__"} {
		t.Run(directory, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			loc := storage.Locations{Home: t.TempDir()}
			root := t.TempDir()
			path := "nested/" + directory + "/input"
			if err := storage.Atomic(filepath.Join(root, path), []byte("original")); err != nil {
				t.Fatal(err)
			}
			old, err := tasks.ResourceContext(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			execution := value.Map{"provider": "codex", "model": "explicit-model", "contract": "fixture-contract"}
			initial, err := tasks.ContinuationCapture(ctx, root, execution)
			if err != nil {
				t.Fatal(err)
			}
			tools, err := RepositoryTools(root, false)
			if err != nil {
				t.Fatal(err)
			}
			id := tasks.ID()
			control, _ := tasks.CreateWorkflow(context.Background(), loc, id, "")
			counts := 0
			e := Engine{Config: config.Loader{Locations: loc}, Lifecycle: control, Freshness: func(ctx context.Context, _ Request) (tasks.Capture, error) {
				return tasks.ContinuationCapture(ctx, root, execution)
			}, Worker: workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
				if r.ID != id+"/0" {
					return Outcome{}, errors.New("blocked sibling")
				}
				counts++
				for _, tool := range tools {
					if tool.Name == "read_file" {
						arguments, _ := json.Marshal(value.Map{"path": path})
						read, err := tool.Execute(ctx, arguments)
						return Outcome{Complete: err == nil, Report: value.Map{"read": read}}, err
					}
				}
				return Outcome{}, errors.New("read tool missing")
			})}
			request := lifecyclePlan(id)
			request.Invocation.Options["tasks"] = []any{value.Map{"skill": "test:read", "role": "reviewer"}, value.Map{"skill": "test:block", "role": "verifier"}}
			request.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}}
			if out, err := e.Execute(ctx, request); err == nil || !lifecycleTasks(t, out)[0].Complete {
				t.Fatal(out, err)
			}
			if err := storage.Atomic(filepath.Join(root, path), []byte("changed")); err != nil {
				t.Fatal(err)
			}
			legacy, err := tasks.ResourceContext(ctx, root)
			if err != nil || !value.Equal(old, legacy) {
				t.Fatal("legacy capture compatibility changed", err)
			}
			changed, err := tasks.ContinuationCapture(ctx, root, execution)
			if err != nil || changed.Fingerprint == initial.Fingerprint {
				t.Fatal("continuation omitted readable directory", err)
			}
			if err := control.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			out, err := e.Execute(ctx, request)
			if err == nil || lifecycleTasks(t, out)[0].Complete || counts != 1 {
				t.Fatal("stale cache-directory outcome reused", out, err, counts)
			}
		})
	}
}

func TestLifecyclePreflightUsesActualSimplificationGroupsBeforeBoundaryWork(t *testing.T) {
	t.Parallel()
	for _, alternatives := range []bool{false, true} {
		for _, valid := range []bool{false, true} {
			t.Run(map[bool]string{false: "no alternatives", true: "with alternatives"}[alternatives]+map[bool]string{false: " invalid same-group edge", true: " valid edge"}[valid], func(t *testing.T) {
				t.Parallel()
				loc := storage.Locations{Home: t.TempDir()}
				native, preparation, controllers := 0, 0, 0
				e := Engine{Config: config.Loader{Locations: loc}, Handlers: map[string]Handler{"dk-workflows:dk-issue-alternatives": func(_ context.Context, r Request) (Outcome, error) {
					controllers++
					return complete(r, value.Map{}), nil
				}}, BeforeLeaf: func(_ context.Context, r Request) (Request, error) { preparation++; return r, nil }, Worker: workerFunc(func(context.Context, Request) (Outcome, error) { native++; return Outcome{Complete: true}, nil })}
				request := lifecyclePlan("root")
				request.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"execution": "sequential", "reviewers": []any{value.Map{"instructions": "scheduled boundary review", "schedule": "start"}}}}}
				request.Invocation.Options["simplification"] = value.Map{"enabled": true, "reviewer": value.Map{"skill": "dk-workflows:dk-code-simplify"}}
				request.Invocation.Options["alternatives"] = value.Map{"enabled": alternatives, "review_skill": "dk-workflows:dk-issue-alternatives"}
				deps := value.Map{"1": []any{"0"}}
				if valid {
					deps["1"] = []any{}
				}
				if alternatives {
					deps = value.Map{"2": []any{"1"}}
					if valid {
						deps["2"] = []any{"0"}
					}
				}
				request.Inputs = value.Map{"task_dependencies": deps}
				out, err := e.Execute(context.Background(), request)
				if valid {
					if err != nil || !out.Complete || native != 2 || preparation != 2 || alternatives && controllers != 1 {
						t.Fatal(out, err, native, preparation, controllers)
					}
				} else if err == nil || native != 0 || preparation != 0 || controllers != 0 {
					t.Fatal("invalid graph started boundary work", out, err, native, preparation, controllers)
				}
			})
		}
	}
}

func TestLifecycleStopBetweenClaimAndNativeLaunchRetainsClaim(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	f.configure = func(_ *Engine, managed *ManagedWorker) {
		spec := managed.Spec
		captures := 0
		managed.Spec = func(ctx context.Context, r Request) (value.Map, error) {
			if r.ID == f.id+"/0" {
				captures++
				if captures == 2 {
					if err := f.control.Transition(ctx, "canceled"); err != nil {
						return nil, err
					}
				}
			}
			return spec(ctx, r)
		}
	}
	if _, err := f.run(tasks.Continuation{}); err == nil || f.counts[f.id+"/0"] != 0 {
		t.Fatal("stop did not prevent launch", err, f.counts)
	}
	entry := nativeEntry(t, f, "0")
	claim := value.String(value.Obj(entry["claim"])["id"])
	if claim == "" {
		t.Fatal("unlaunched reserved claim lost", entry)
	}
	f.configure = nil
	out, err := f.resume(t, tasks.Continuation{})
	if err == nil || f.counts[f.id+"/0"] != 0 {
		t.Fatal("claim silently replayed", out, err, f.counts)
	}
	out, err = f.resume(t, tasks.Continuation{Recover: claim})
	if err == nil || !lifecycleTasks(t, out)[0].Complete || f.counts[f.id+"/0"] != 1 {
		t.Fatal("matching retained claim could not recover", out, err, f.counts)
	}
}

func TestLifecycleRecordsOutcomeEncodingFailure(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	e := Engine{Config: config.Loader{Locations: f.loc}, Lifecycle: f.control,
		Freshness: func(context.Context, Request) (tasks.Capture, error) {
			return tasks.Capture{Fingerprint: "original", Cacheable: true}, nil
		},
		Worker: workerFunc(func(ctx context.Context, req Request) (Outcome, error) {
			return Outcome{Complete: true, Report: value.Map{"invalid": make(chan int)}}, nil
		})}
	out, err := e.Execute(context.Background(), Request{ID: f.id, Invocation: config.Invocation{Skill: "dk-workflows:dk-plain-english", Required: true}})
	if err == nil || out.Complete || !strings.Contains(err.Error(), "unsupported type") {
		t.Fatal(out, err)
	}
	state, err := storage.Read(filepath.Join(f.control.Root, "control.json"))
	task := value.Obj(value.Obj(state["tasks"])[f.id])
	if err != nil || state["state"] != "blocked" || task["state"] != "blocked" {
		t.Fatal(state, err)
	}
	raw, err := f.control.Outcome(task)
	if err != nil || !strings.Contains(string(raw), "unsupported type") {
		t.Fatal(string(raw), err)
	}
}

func TestLifecycleInterruptsMissingManagedReference(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	f.configure = func(e *Engine, _ *ManagedWorker) {
		e.AfterLeaf = func(ctx context.Context, req Request, out Outcome) (Outcome, error) {
			if req.ID == f.id+"/0" {
				return out, os.Rename(f.store.Manifest(), f.store.Manifest()+".saved")
			}
			return out, nil
		}
	}
	out, err := f.run(tasks.Continuation{})
	if err == nil || out.Complete {
		t.Fatal(out, err)
	}
	state, err := storage.Read(filepath.Join(f.control.Root, "control.json"))
	task := value.Obj(value.Obj(state["tasks"])[f.id+"/0"])
	if err != nil || state["state"] != "blocked" || task["state"] != "interrupted" || task["native_claim"] == nil {
		t.Fatal(state, err)
	}
	if err = os.Rename(f.store.Manifest()+".saved", f.store.Manifest()); err != nil {
		t.Fatal(err)
	}
	f.configure = nil
	f.finishBlocked = true
	if out, err = f.resume(t, tasks.Continuation{Retry: true}); err != nil || !out.Complete || f.counts[f.id+"/0"] != 1 {
		t.Fatal(out, err, f.counts)
	}
}
