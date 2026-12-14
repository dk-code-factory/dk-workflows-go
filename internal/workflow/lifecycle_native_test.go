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
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
	"time"
)

type nativeContinuationFixture struct {
	loc                               storage.Locations
	loader                            config.Loader
	directory, runtime, id, selection string
	control                           *tasks.Workflow
	calls, prepared                   map[string]int
	observed                          map[string]value.Map
	guidance                          map[string]string
	completeAll                       bool
}

func newNativeContinuationFixture(t *testing.T) *nativeContinuationFixture {
	t.Helper()
	f := &nativeContinuationFixture{loc: storage.Locations{Home: t.TempDir()}, directory: t.TempDir(), runtime: t.TempDir(), id: tasks.ID(), selection: "selection-original", calls: map[string]int{}, prepared: map[string]int{}, observed: map[string]value.Map{}, guidance: map[string]string{}}
	f.loader = config.Loader{Locations: f.loc}
	var err error
	f.control, err = tasks.CreateWorkflow(context.Background(), f.loc, f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Atomic(filepath.Join(f.runtime, ".universal-runtime"), []byte("universal-ai-sdk-native-v2\n")); err != nil {
		t.Fatal(err)
	}
	f.settings(t, 72, "original guidance", false)
	return f
}
func (f *nativeContinuationFixture) settings(t *testing.T, wrap int, appendText string, unrelated bool) {
	t.Helper()
	path, err := f.loader.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	skills := value.Map{"dk-workflows:dk-commit-message": value.Map{"options": value.Map{"body_wrap_length": wrap}, "behavior": value.Map{"default": value.Map{"append": appendText}}}}
	if unrelated {
		skills["dk-workflows:dk-code-simplify"] = value.Map{"behavior": value.Map{"default": value.Map{"append": "unrelated guidance"}}}
	}
	if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": skills}); err != nil {
		t.Fatal(err)
	}
}
func (f *nativeContinuationFixture) request() Request {
	r := lifecyclePlan(f.id)
	r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-commit-message"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}}
	r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}}
	return r
}
func (f *nativeContinuationFixture) worker() *SDKWorker {
	w := &SDKWorker{Provider: agents.Codex, Model: "gpt-fixture", Config: f.loader, Directory: f.directory, Repository: "github.com/o/r"}
	w.AssignmentSetup = func(ctx context.Context, p agents.Provider, r Request) (map[string]any, string, error) {
		return InstallAssignment(ctx, f.runtime, p, r, f.loader, w.Repository, "")
	}
	w.AssignmentReader = func(name string) (agents.Tool, error) { return AssignmentReader(f.runtime, name) }
	w.OnResult = w.RecordResult
	w.Backend = leafBackend(func(ctx context.Context, request agents.Request) (agents.Response, error) {
		index := strings.IndexByte(request.Prompt, '{')
		if index < 0 {
			return agents.Response{}, errors.New("fixture prompt missing")
		}
		payload, err := value.Object([]byte(request.Prompt[index:]))
		if err != nil {
			return agents.Response{}, err
		}
		id := value.String(payload["assignment"])
		f.calls[id]++
		f.observed[id] = payload
		for _, tool := range request.Agent.Tools {
			if tool.Name == "read_assignment" {
				read, err := tool.Execute(ctx, json.RawMessage(`{}`))
				if err != nil {
					return agents.Response{}, err
				}
				f.guidance[id] = value.String(value.Obj(read)["content"])
			}
		}
		raw, err := value.Canonical(completionFixtureReport(value.Map{"complete": id == f.id+"/0" || f.completeAll, "findings": []any{}, "evidence": []any{"fixture source"}, "summary": "offline native fixture"}))
		return agents.Response{Text: string(raw)}, err
	})
	return w
}
func (f *nativeContinuationFixture) run() (Outcome, error) {
	return f.runContext(context.Background())
}
func (f *nativeContinuationFixture) runContext(ctx context.Context) (Outcome, error) {
	w := f.worker()
	e := Engine{Config: f.loader, Repository: w.Repository, Lifecycle: f.control, Worker: w, Freshness: func(ctx context.Context, r Request) (tasks.Capture, error) {
		return w.continuationCapture(ctx, r, "fixture-external-runtime-contract", filepath.Join(f.runtime, ".universal-runtime"))
	}, BeforeLeaf: func(_ context.Context, r Request) (Request, error) {
		f.prepared[r.ID]++
		r.Inputs = value.Merge(r.Inputs, value.Map{"repository_decisions": value.Map{"selection_fingerprint": f.selection}})
		return r, nil
	}}
	return e.Execute(ctx, f.request())
}
func (f *nativeContinuationFixture) resume(t *testing.T) (Outcome, error) {
	t.Helper()
	if err := f.control.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f.run()
}

func TestLifecycleNonPRCapturesSelectedPolicyAndPreparedInputs(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"selected options", "selected behavior", "prepared selection", "unrelated settings"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newNativeContinuationFixture(t)
			out, err := f.run()
			if err == nil || !lifecycleTasks(t, out)[0].Complete {
				t.Fatal(out, err)
			}
			first := f.observed[f.id+"/0"]
			if value.Int(value.Obj(first["options"])["body_wrap_length"]) != 72 || value.Obj(value.Obj(first["inputs"])["repository_decisions"])["selection_fingerprint"] != "selection-original" || !strings.Contains(f.guidance[f.id+"/0"], "original guidance") {
				t.Fatal("fixture did not consume actual resolved inputs", first, f.guidance)
			}
			// The leaf's invocation has no local options or behavior; mutations remain
			// scoped reads and are not masked by an invocation-level copy.
			groups, err := config.Groups(f.request().Invocation.Options["tasks"])
			if err != nil || len(groups[0][0].Options) != 0 || len(groups[0][0].Behavior) != 0 {
				t.Fatal(groups, err)
			}
			switch mode {
			case "selected options":
				f.settings(t, 50, "original guidance", false)
			case "selected behavior":
				f.settings(t, 72, "changed guidance", false)
			case "prepared selection":
				f.selection = "selection-current"
			case "unrelated settings":
				f.settings(t, 72, "original guidance", true)
			}
			out, err = f.resume(t)
			completed := lifecycleTasks(t, out)[0]
			if err == nil || f.calls[f.id+"/0"] != 1 {
				t.Fatal("continuation reran native work", out, err, f.calls)
			}
			if mode == "unrelated settings" {
				if !completed.Complete || !completed.Reused {
					t.Fatal("unrelated policy invalidated selected work", out, err)
				}
			} else if completed.Complete || completed.Reused || !strings.Contains(completed.Error, "inputs changed") {
				t.Fatal("stale Go-owned inputs were reused", out, err)
			}
		})
	}
}

func TestLifecycleNonPRRequiresRetainedNativeOriginals(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"deleted receipt", "corrupt receipt"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newNativeContinuationFixture(t)
			out, err := f.run()
			if err == nil || !lifecycleTasks(t, out)[0].Complete {
				t.Fatal(out, err)
			}
			first := lifecycleTasks(t, out)[0]
			ref := first.NativeEvidence
			if ref == nil || ref["assignment"] != f.id+"/0" || ref["task_id"] != first.Evidence {
				t.Fatal("missing original SDK evidence reference", first)
			}
			root, err := f.loc.Path("tasks")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "native-results", value.String(ref["file"]))
			result, err := tasks.ValidateNativeReceipt(context.Background(), f.loc, f.id+"/0", ref)
			if err != nil || value.Hash([]byte(value.String(result["text"]))) != ref["original_sha256"] {
				t.Fatal("reference does not validate actual original", result, err)
			}
			if mode == "deleted receipt" {
				err = os.Remove(path)
			} else {
				err = storage.Atomic(path, []byte(`{"assignment":"corrupt","result":{}}`))
			}
			if err != nil {
				t.Fatal(err)
			}
			before := f.prepared[f.id+"/0"]
			out, err = f.resume(t)
			completed := lifecycleTasks(t, out)[0]
			if err == nil || completed.Complete || completed.Reused || f.calls[f.id+"/0"] != 1 || f.prepared[f.id+"/0"] != before {
				t.Fatal("normalized artifact masked invalid native original", out, err, f.calls, f.prepared)
			}
		})
	}
}

func TestLifecycleNonPRTerminalRecoveryValidatesOriginalReferences(t *testing.T) {
	t.Parallel()
	f := newNativeContinuationFixture(t)
	// A retained successful semantic checkpoint can coexist with an incomplete
	// sibling before the outer transport receipt is written.
	out, err := f.run()
	if err == nil {
		t.Fatal("expected blocked sibling")
	}
	if err = f.control.ValidateLocalOriginals(context.Background(), f.loc); err != nil {
		t.Fatal(err)
	}
	ref := lifecycleTasks(t, out)[0].NativeEvidence
	root, err := f.loc.Path("tasks")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(root, "native-results", value.String(ref["file"]))); err != nil {
		t.Fatal(err)
	}
	if err = f.control.ValidateLocalOriginals(context.Background(), f.loc); err == nil {
		t.Fatal("transport recovery ignored missing native original")
	}
}

func TestLifecyclePostNativeFailureBlocksOnlyRequiredDependents(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"required validation", "optional validation", "required storage"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.finishBlocked = true
			f.requestOverride = func(r Request) Request {
				r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-code-simplify", "role": "reviewer", "required": mode != "optional validation"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-commit-message", "role": "drafter"}}
				r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}}
				return r
			}
			if mode == "required storage" {
				obstructLifecycleOutcome(t, f)
			} else {
				f.configure = func(e *Engine, _ *ManagedWorker) {
					e.AfterLeaf = func(_ context.Context, r Request, out Outcome) (Outcome, error) {
						if r.ID == f.id+"/0" {
							if !out.Complete {
								t.Error("fixture must start with a successful native outcome")
							}
							return out, errors.New("post-native decision revalidation failed")
						}
						return out, nil
					}
				}
			}
			out, err := f.run(tasks.Continuation{})
			rows := lifecycleTasks(t, out)
			if mode == "optional validation" {
				if err != nil || !out.Complete || !rows[0].Optional || f.counts[f.id+"/1"] != 1 {
					t.Fatal("optional failure unexpectedly blocked dependency", out, err, f.counts)
				}
			} else if err == nil || rows[0].Complete || rows[0].Error == "" || rows[1].Complete || !strings.Contains(rows[1].Error, "blocked by dependency") || f.counts[f.id+"/1"] != 0 {
				t.Fatal("failed required prerequisite admitted dependent", out, err, f.counts)
			}
			if f.counts[f.id+"/2"] != 1 {
				t.Fatal("unrelated sibling did not continue", out, f.counts)
			}
			original, err := f.store.Saved(nativeEntry(t, f, "0"))
			if err != nil || original["status"] != "complete" || value.Obj(original["normalized"])["complete"] != true {
				t.Fatal("execution failure overwrote immutable semantic original", original, err)
			}
		})
	}
}

func TestDependencyAdmissionRejectsRecordedErrorWithCompleteTrue(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	r := lifecyclePlan("root")
	r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}}
	called := map[string]int{}
	e := Engine{Config: config.Loader{Locations: loc}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		called[r.ID]++
		if r.ID == "root/0" {
			return Outcome{Complete: true, Error: "recorded post-native failure"}, nil
		}
		return Outcome{Complete: true}, nil
	})}
	out, err := e.Execute(context.Background(), r)
	if err == nil || out.Complete || called["root/1"] != 0 || called["root/2"] != 1 {
		t.Fatal(out, err, called)
	}
}

func TestNonPRSDKTerminalEnvelopeRecoveryRequiresOriginalReceipt(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"valid original", "valid directory alias", "deleted original", "corrupt original"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newNativeContinuationFixture(t)
			f.completeAll = true
			if mode == "valid directory alias" {
				alias := filepath.Join(t.TempDir(), "checkout")
				if err := os.Symlink(f.directory, alias); err != nil {
					t.Fatal(err)
				}
				f.directory = alias
			}
			finished := make(chan string, 1)
			runner := func(_ context.Context, id string, in plugin.Input) (value.Map, error) {
				f.id = id
				var err error
				f.control, err = tasks.OpenWorkflow(f.loc, id, in.Directory)
				if err != nil {
					return nil, err
				}
				out, err := f.run()
				if err != nil {
					return nil, err
				}
				raw, err := json.Marshal(out)
				if err != nil {
					return nil, err
				}
				result, err := value.Object(raw)
				if err != nil {
					return nil, err
				}
				root, err := f.loc.Path("tasks")
				if err != nil {
					return nil, err
				}
				path := filepath.Join(root, "plugin-runs", id, "run.json")
				if err = os.Rename(path, path+".retained"); err != nil {
					return nil, err
				}
				if err = os.Mkdir(path, 0700); err != nil {
					return nil, err
				}
				finished <- id
				return result, nil
			}
			cleanup := func(m *plugin.Manager) {
				t.Cleanup(func() {
					closing, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if err := m.Close(closing); err != nil {
						t.Error(err)
					}
				})
			}
			first, err := plugin.New(ctx, f.loc, runner)
			if err != nil {
				t.Fatal(err)
			}
			cleanup(first)
			in := plugin.Input{Skill: "dk-workflows:dk-pr-fix", Request: "offline SDK terminal recovery", Directory: f.directory, Options: f.request().Invocation.Options, Inputs: f.request().Inputs, ReuseContract: "fixture-external-runtime-contract"}
			accepted, err := first.Start(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case id := <-finished:
				if id != accepted["id"] {
					t.Fatal(id, accepted)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("SDK terminal fixture did not complete")
			}
			closing, cancel := context.WithTimeout(ctx, 5*time.Second)
			err = first.Close(closing)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
			root, err := f.loc.Path("tasks")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "plugin-runs", f.id, "run.json")
			if err = os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err = os.Rename(path+".retained", path); err != nil {
				t.Fatal(err)
			}
			control, err := storage.Read(filepath.Join(f.control.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			row := value.Obj(value.Obj(control["tasks"])[f.id+"/0"])
			raw, err := f.control.Outcome(row)
			if err != nil {
				t.Fatal(err)
			}
			out, err := value.Object(raw)
			if err != nil {
				t.Fatal(err)
			}
			receipt := filepath.Join(root, "native-results", value.String(value.Obj(out["native_evidence"])["file"]))
			if mode == "deleted original" {
				err = os.Remove(receipt)
			} else if mode == "corrupt original" {
				err = storage.Atomic(receipt, []byte(`{}`))
			}
			if err != nil {
				t.Fatal(err)
			}
			revalidations := 0
			second, err := plugin.New(ctx, f.loc, func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
				revalidations++
				expectedDirectory, err := filepath.EvalSymlinks(f.directory)
				if err != nil {
					return nil, err
				}
				actualDirectory, err := filepath.EvalSymlinks(in.Directory)
				if err != nil {
					return nil, err
				}
				if id != f.id || actualDirectory != expectedDirectory {
					return nil, errors.New("terminal revalidation changed accepted identity")
				}
				out, err := f.runContext(ctx)
				if err != nil {
					return nil, err
				}
				raw, err := json.Marshal(out)
				if err != nil {
					return nil, err
				}
				return value.Object(raw)
			})
			if err != nil {
				t.Fatal(err)
			}
			cleanup(second)
			result, err := second.Resume(ctx, f.id, tasks.Continuation{})
			if strings.HasPrefix(mode, "valid") {
				if err != nil || result["state"] != "queued" {
					t.Fatal(result, err)
				}
				result, err = second.Wait(ctx, f.id, 5*time.Second)
				if err != nil || result["state"] != "succeeded" || value.Obj(result["result"])["complete"] != true {
					t.Fatal(result, err)
				}
				if revalidations != 1 {
					t.Fatal("successful terminal recovery skipped freshness checks", revalidations)
				}
			} else if err == nil {
				t.Fatal("terminal transport accepted damaged native evidence", result)
			}
			if f.calls[f.id+"/0"] != 1 || f.calls[f.id+"/1"] != 1 {
				t.Fatal("terminal recovery duplicated semantic work", f.calls)
			}
		})
	}
}
