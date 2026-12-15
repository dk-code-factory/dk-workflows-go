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

type externalFixture struct {
	event  string
	checks func()
}

func (f *externalFixture) api(_ context.Context, method, path string, _ value.Map) (any, error) {
	if method != "GET" {
		return nil, errors.New("observer must not mutate")
	}
	head := strings.Repeat("a", 40)
	if f.event == "head" {
		head = strings.Repeat("c", 40)
	}
	switch {
	case f.event == "unavailable":
		return nil, errors.New("GitHub unavailable")
	case path == "repos/o/r/pulls/1":
		p := handlerPull(head)
		switch f.event {
		case "closed":
			p["state"] = "closed"
		case "merged":
			p["state"], p["merged"] = "closed", true
		case "base":
			value.Obj(p["base"])["sha"] = strings.Repeat("d", 40)
		}
		return p, nil
	case path == "repos/o/r/git/ref/heads/topic":
		if f.event == "deleted" {
			return nil, errors.New("404: resource missing or hidden")
		}
		return value.Map{"object": value.Map{"sha": head}}, nil
	case path == "repos/o/r/git/ref/heads/main":
		target := strings.Repeat("b", 40)
		if f.event == "target" {
			target = strings.Repeat("e", 40)
		}
		return value.Map{"object": value.Map{"sha": target}}, nil
	case path == "repos/o/r":
		return value.Map{"permissions": value.Map{"push": f.event != "permission"}}, nil
	case strings.Contains(path, "/check-runs?"):
		if f.checks != nil {
			f.checks()
		}
		return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 1, "head_sha": head, "name": "test", "status": "completed", "conclusion": "success"}}}, nil
	case strings.Contains(path, "/status?"):
		return value.Map{"total_count": 0, "statuses": []any{}}, nil
	}
	return nil, errors.New("unexpected API route: " + path)
}

func externalRuntime(t *testing.T, f *externalFixture) *Runtime {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	return &Runtime{Engine: &Engine{Config: config.Loader{Locations: loc}}, API: decisionAPI(f.api), Locations: loc, Directory: t.TempDir(), Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/1"}
}

func TestExternalLifecycleEditingAndReadyGates(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"editing", "mark-ready"} {
		for _, event := range []string{"head", "base", "target", "closed", "merged", "deleted", "permission", "unavailable"} {
			t.Run(boundary+"/"+event, func(t *testing.T) {
				t.Parallel()
				f := &externalFixture{}
				r := externalRuntime(t, f)
				pin, err := r.ObserveBoundary(context.Background(), boundary)
				if err != nil {
					t.Fatal(err)
				}
				f.event = event
				if err = r.CheckBoundary(context.Background(), boundary, pin); err == nil {
					t.Fatal("accepted changed lifecycle")
				}
				// A fresh controller can recover observation after access is restored;
				// this grants neither reopening nor resource recreation.
				if event == "permission" || event == "unavailable" {
					f.event = ""
					fresh := *r
					if err = fresh.CheckBoundary(context.Background(), boundary, pin); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

func TestExternalLifecycleWriteToolChecksBeforeAndAfterEffect(t *testing.T) {
	t.Parallel()
	for _, after := range []bool{false, true} {
		t.Run(map[bool]string{false: "before", true: "after"}[after], func(t *testing.T) {
			t.Parallel()
			f := &externalFixture{}
			r := externalRuntime(t, f)
			request, err := r.RefreshStageContext(context.Background(), Request{Role: "implementation"})
			if err != nil {
				t.Fatal(err)
			}
			tools, err := r.RepositoryTools(true, request)
			if err != nil {
				t.Fatal(err)
			}
			for i := range tools {
				if tools[i].Name != "write_file" {
					continue
				}
				if after {
					// Inject the external push exactly after the atomic local write.
					api := r.API
					r.API = decisionAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
						if _, err := os.Stat(filepath.Join(r.Directory, "new.go")); err == nil {
							f.event = "head"
						}
						return api.Call(ctx, method, path, body)
					})
				} else {
					f.event = "closed"
				}
				result, err := tools[i].Execute(context.Background(), json.RawMessage(`{"path":"new.go","content":"preserved edit","expected_sha256":""}`))
				if err == nil {
					t.Fatal("write race accepted")
				}
				b, readErr := os.ReadFile(filepath.Join(r.Directory, "new.go"))
				if after {
					if readErr != nil || string(b) != "preserved edit" || value.Obj(result)["effect"] != "applied-needs-reconciliation" {
						t.Fatal(result, readErr)
					}
				} else if !errors.Is(readErr, os.ErrNotExist) {
					t.Fatal("blocked write changed source", readErr)
				}
				return
			}
			t.Fatal("write tool missing")
		})
	}
}

func TestExternalLifecycleCIRejectsChangesWhileReadingChecks(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"head", "base", "target", "closed", "merged", "deleted", "unavailable"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			f := &externalFixture{}
			f.checks = func() { f.event = event }
			r := externalRuntime(t, f)
			out, err := r.waitCI(context.Background(), Request{ID: "ci", Invocation: config.Invocation{Skill: "dk-workflows:dk-ci"}})
			if err == nil || out.Complete || out.State != "blocked" || out.Report["lifecycle"] == nil {
				t.Fatal(out, err)
			}
		})
	}
}

func TestExternalLifecycleNativeResultAndClaimsSurviveFreshSession(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"head", "target", "closed", "merged", "deleted", "unavailable"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.finishBlocked = true
			live := &externalFixture{}
			r := externalRuntime(t, live)
			f.before, f.definition.Refresh = r.RefreshStageContext, r.RefreshStageContext
			f.requestOverride = func(request Request) Request {
				request.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-code-simplify", "role": "reviewer"}}
				request.Inputs = nil
				return request
			}
			f.configure = func(_ *Engine, managed *ManagedWorker) {
				native := managed.Worker
				managed.Worker = workerFunc(func(ctx context.Context, request Request) (Outcome, error) {
					out, err := native.Execute(ctx, request)
					live.event = event
					return out, err
				})
			}
			out, err := f.run(tasks.Continuation{})
			if err == nil || out.Complete || lifecycleTasks(t, out)[0].Report["freshness"] != "needs-refresh" {
				t.Fatal(out, err)
			}
			before, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			entryCount := 0
			for _, raw := range value.Obj(before["entries"]) {
				entry := value.Obj(raw)
				if entry["claim"] == nil || len(value.List(entry["attempts"])) != 1 || value.Obj(entry["claim"])["stale_result"] == nil {
					t.Fatal("lost retained native evidence", entry)
				}
				entryCount++
			}
			if entryCount != 1 {
				t.Fatal(before)
			}
			// Reopen both stores rather than reusing process-local completion.
			f.store, err = tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", f.directory)
			if err != nil {
				t.Fatal(err)
			}
			f.definition.Store = f.store
			f.control, err = tasks.OpenWorkflow(f.loc, f.id, f.directory)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.resume(t, tasks.Continuation{}); err == nil || f.counts[f.id+"/0"] != 1 {
				t.Fatal("replayed native work", err, f.counts)
			}
			after, err := f.store.Read()
			if err != nil || !value.Equal(before, after) {
				t.Fatal("recovery changed claims/originals/budgets", err)
			}
		})
	}
}

func TestExternalLifecycleBaseAndTargetBindingsRemainIndependent(t *testing.T) {
	t.Parallel()
	for _, selected := range []string{"head", "base", "target", "none"} {
		for _, changed := range []string{"head", "base", "target"} {
			for _, timing := range []string{"native", "resume"} {
				for _, phase := range []string{"before", "first-pr", "head-ref", "second-pr"} {
					t.Run(selected+"/"+changed+"/"+timing+"/"+phase, func(t *testing.T) {
						t.Parallel()
						f := newLifecycleFixture(t)
						f.finishBlocked = true
						fixtureRuntime := filepath.Join(f.loc.Home, "fixture-native-runtime")
						if err := storage.Atomic(fixtureRuntime, []byte("in-memory native receipt fixture v1\n")); err != nil {
							t.Fatal(err)
						}
						live := &externalFixture{}
						armed := false
						arm := func() {
							if phase == "before" {
								live.event = changed
							} else {
								armed = true
							}
						}
						bindRuntime := func() {
							r := externalRuntime(t, live)
							pullReads := 0
							r.API = decisionAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
								isPull := path == "repos/o/r/pulls/1"
								if armed && isPull {
									pullReads++
								}
								if armed && (phase == "head-ref" && strings.HasSuffix(path, "/heads/topic") || phase == "second-pr" && isPull && pullReads == 2) {
									live.event, armed = changed, false
								}
								result, err := live.api(ctx, method, path, body)
								if armed && phase == "first-pr" && isPull {
									live.event, armed = changed, false
								}
								return result, err
							})
							f.before, f.definition.Refresh = r.RefreshStageContext, r.RefreshStageContext
						}
						bindRuntime()
						f.requestOverride = func(request Request) Request {
							request.Invocation.Options["tasks"] = []any{
								value.Map{"skill": "dk-workflows:dk-code-simplify", "role": "reviewer"},
								value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"},
								value.Map{"skill": "dk-workflows:dk-asd-ste100", "role": "verifier"},
							}
							selectedInputs := []any{}
							if selected != "none" {
								selectedInputs = append(selectedInputs, selected)
							}
							request.Inputs = value.Map{
								"task_dependencies": value.Map{"0": []any{}, "1": []any{}, "2": []any{"0"}},
								"task_bindings": value.Map{
									"0": value.Map{"paths": []any{}, "inputs": selectedInputs},
									"1": value.Map{"paths": []any{}, "inputs": []any{}},
									"2": value.Map{"paths": []any{}, "inputs": []any{}},
								},
							}
							return request
						}
						f.configure = func(_ *Engine, managed *ManagedWorker) {
							capture := managed.Spec
							managed.Spec = func(ctx context.Context, request Request) (value.Map, error) {
								spec, err := capture(ctx, request)
								if err != nil {
									return spec, err
								}
								// This worker returns in-memory fixture receipts; its runtime
								// is these pinned bytes, not the large race-instrumented test
								// harness. Keep actual LeafDefinition source/input selection,
								// native claims/evidence and all acceptance/reuse captures.
								value.Obj(value.Obj(spec["skill"])["resources"])["go_runtime"] = fixtureRuntime
								return spec, nil
							}
							native := managed.Worker
							managed.Worker = workerFunc(func(ctx context.Context, request Request) (Outcome, error) {
								out, err := native.Execute(ctx, request)
								if timing == "native" && strings.HasSuffix(request.ID, "/0") {
									arm()
								}
								return out, err
							})
						}
						assertOutcome := func(out Outcome, err error, invalid bool, reused bool) {
							t.Helper()
							rows := lifecycleTasks(t, out)
							if invalid {
								if err == nil || out.Complete || rows[0].Complete || rows[2].Complete || !strings.Contains(rows[2].Error, "blocked by dependency") {
									t.Fatal("selected change released affected work", out, err)
								}
							} else if err != nil || !out.Complete || !rows[0].Complete || !rows[2].Complete || reused && (!rows[0].Reused || !rows[2].Reused) {
								t.Fatal("unselected change invalidated completed work", out, err)
							}
							if !rows[1].Complete || reused && !rows[1].Reused {
								t.Fatal("independent sibling lost reuse", out, err)
							}
						}
						out, err := f.run(tasks.Continuation{})
						assertOutcome(out, err, timing == "native" && selected == changed, false)
						before, err := f.store.Read()
						if err != nil {
							t.Fatal(err)
						}
						// This is the real manifest containing successful originals/native
						// receipts, or the retained stale claim when a selected pin moved.
						for _, raw := range value.Obj(before["entries"]) {
							entry := value.Obj(raw)
							if len(value.List(entry["attempts"])) != 1 || entry["result"] == nil && value.Obj(entry["claim"])["stale_result"] == nil {
								t.Fatal("original native evidence missing", entry)
							}
						}
						if timing == "resume" {
							arm()
						}
						f.store, err = tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", f.directory)
						if err != nil {
							t.Fatal(err)
						}
						f.definition.Store = f.store
						f.control, err = tasks.OpenWorkflow(f.loc, f.id, f.directory)
						if err != nil {
							t.Fatal(err)
						}
						bindRuntime()
						out, err = f.resume(t, tasks.Continuation{})
						assertOutcome(out, err, selected == changed, true)
						after, err := f.store.Read()
						if err != nil || !value.Equal(before, after) || f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 {
							t.Fatal("fresh-session reuse changed originals/receipts/claims/budgets or replayed work", err, f.counts)
						}
					})
				}
			}
		}
	}
}
