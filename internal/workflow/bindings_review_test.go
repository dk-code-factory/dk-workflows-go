package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestStageBindingsDirectoryKnowledgeReachesWorkerAndInvalidatesDependents(t *testing.T) {
	t.Parallel()
	for _, selectedPath := range []string{"src", "alias", "alias/parser.go"} {
		t.Run(selectedPath, func(t *testing.T) {
			t.Parallel()
			testStageBindingsDirectoryKnowledge(t, selectedPath)
		})
	}
}

func testStageBindingsDirectoryKnowledge(t *testing.T, selectedPath string) {
	t.Helper()
	ctx := context.Background()
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	for _, name := range []string{"src/parser.go", "unrelated"} {
		if err := storage.Atomic(filepath.Join(f.directory, name), []byte("source")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("src", filepath.Join(f.directory, "alias")); err != nil {
		t.Fatal(err)
	}
	runtime := Runtime{Engine: &Engine{Config: f.definition.Config}, Locations: f.loc, Repository: "github.com/o/r", Directory: f.directory}
	s, err := runtime.decisionStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Capture(ctx, decisions.Source{ID: "proof", Kind: "user", Author: "user:1", CheckedAt: "2026-12-11T12:00:00Z"}, []byte("Preserve parser callback order")); err != nil {
		t.Fatal(err)
	}
	put := func(id, kind, path string, revision int) decisions.Decision {
		t.Helper()
		d := decisions.Decision{ID: id, Revision: revision, Constraint: "Preserve callback order", Rationale: "Consumers observe completion", UnsafeSimplification: "Swap callbacks", Consequence: "Consumers observe freed state", Scope: decisions.Scope{Statement: "Parser callbacks", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: kind, Path: path}}}}}, Status: "provisional", Sources: []string{"proof"}, DiscoveredAt: "2026-12-11T12:00:00Z"}
		if _, err := s.PutDecision(ctx, "", d); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Update(ctx, "", func(c *decisions.Catalog) error { c.Coverage.Candidates[id] = "accepted"; return nil }); err != nil {
			t.Fatal(err)
		}
		return d
	}
	fileDecision := put("file", "file", "src/parser.go", 1)
	put("directory", "directory", "src", 1)
	put("glob", "glob", "src/*.go", 1)
	f.definition.Refresh = runtime.RefreshDecisionContext
	f.before = func(ctx context.Context, r Request) (Request, error) {
		if decisionDependent(r) {
			return runtime.selectDecisionContext(ctx, r)
		}
		return r, nil
	}
	f.requestOverride = func(r Request) Request {
		r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-code-simplify", "role": "reviewer"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-asd-ste100", "role": "verifier"}}
		r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{selectedPath}}, "1": value.Map{"paths": []any{}}, "2": value.Map{"paths": []any{"unrelated"}}}}
		return r
	}
	f.configure = func(_ *Engine, managed *ManagedWorker) {
		native := managed.Worker
		managed.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			if strings.HasSuffix(r.ID, "/0") {
				raw, err := value.Canonical(r.Inputs["repository_decisions"])
				if err != nil {
					t.Fatal(err)
				}
				selected, err := value.Object(raw)
				if err != nil {
					t.Fatal(err)
				}
				ids := map[string]bool{}
				for _, raw := range value.List(selected["commitments"]) {
					ids[value.String(value.Obj(value.Obj(raw)["decision"])["id"])] = true
				}
				if !ids["file"] || !ids["directory"] || !ids["glob"] || len(ids) != 3 {
					t.Fatal("directory-scoped worker missed governing knowledge", selected)
				}
			}
			return native.Execute(ctx, r)
		})
	}
	if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	put("outside", "file", "elsewhere.go", 1)
	if out, err := f.resume(t, tasks.Continuation{}); err != nil || !out.Complete || !lifecycleTasks(t, out)[0].Reused {
		t.Fatal("unrelated knowledge invalidated directory scope", out, err)
	}
	fileDecision.Revision = 2
	fileDecision.Constraint = "Preserve callback order and retain parser ownership"
	if _, err := s.PutDecision(ctx, "", fileDecision); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, "", func(c *decisions.Catalog) error { c.Coverage.Candidates[fileDecision.ID] = "accepted"; return nil }); err != nil {
		t.Fatal(err)
	}
	out, err := f.resume(t, tasks.Continuation{})
	rows := lifecycleTasks(t, out)
	if err == nil || rows[0].Complete || rows[1].Complete || !strings.Contains(rows[0].Error, "needs-refresh") || !strings.Contains(rows[1].Error, "blocked by dependency") || !rows[2].Reused {
		t.Fatal(out, err)
	}
	if f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 || f.counts[f.id+"/2"] != 1 {
		t.Fatal("knowledge refresh replayed native work", f.counts)
	}
}

func TestStageBindingsHoistedReviewersKeepSelectedAndEmptyScopes(t *testing.T) {
	t.Parallel()
	for _, schedule := range []string{"start", "end", "both"} {
		for _, empty := range []bool{false, true} {
			name := schedule + map[bool]string{false: "/selected", true: "/empty"}[empty]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := newLifecycleFixture(t)
				for _, name := range []string{"src/parser.go", "foreign"} {
					if err := storage.Atomic(filepath.Join(f.directory, name), []byte("source")); err != nil {
						t.Fatal(err)
					}
				}
				paths := []any{}
				if !empty {
					paths = append(paths, "src")
				}
				f.requestOverride = func(r Request) Request {
					r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{value.Map{"instructions": "Review the supplied source", "schedule": schedule}}}}}
					slot := "0"
					if schedule == "both" {
						r.Invocation.Options["alternatives"] = value.Map{"enabled": true, "review_skill": "dk-workflows:dk-issue-alternatives"}
						slot = "1" // the alternatives prefix occupies the first task slot
					}
					r.Inputs = value.Map{"foreign": "unselected evidence", "task_bindings": value.Map{slot: value.Map{"paths": paths, "inputs": []any{}}}}
					return r
				}
				calls := map[string]int{}
				f.configure = func(e *Engine, m *ManagedWorker) {
					e.Handlers = map[string]Handler{"dk-workflows:dk-issue-alternatives": func(_ context.Context, r Request) (Outcome, error) { return complete(r, value.Map{}), nil }}
					m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
						calls[r.ReviewerPhase]++
						if r.Binding == nil || r.Binding.Paths == nil || r.Binding.Inputs == nil || r.Inputs["foreign"] != nil || !value.Equal(*r.Binding.Paths, paths) {
							t.Fatal("hoisted reviewer lost its composite binding", r)
						}
						tools, err := ScopedRepositoryTools(f.directory, false, r)
						if err != nil {
							t.Fatal(err)
						}
						for _, tool := range tools {
							if tool.Name != "read_file" {
								continue
							}
							if _, err := tool.Execute(ctx, json.RawMessage(`{"path":"foreign"}`)); err == nil {
								t.Fatal("hoisted reviewer read foreign source")
							}
							_, err := tool.Execute(ctx, json.RawMessage(`{"path":"src/parser.go"}`))
							if empty == (err == nil) {
								t.Fatal("hoisted reviewer source scope changed", empty, err)
							}
						}
						report := completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{}})
						raw, _ := value.Canonical(report)
						return Outcome{Complete: true, Original: raw, Report: report, Evidence: r.ID, NativeReceipt: value.Map{"taskId": r.ID, "text": string(raw), "cost": value.Map{"status": "completed"}}}, nil
					})
				}
				if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
					t.Fatal(out, err)
				}
				want := 1
				if schedule == "both" {
					want = 2
				}
				if calls["start"]+calls["end"] != want {
					t.Fatal(calls)
				}
				if err := os.WriteFile(filepath.Join(f.directory, "foreign"), []byte("edited"), 0600); err != nil {
					t.Fatal(err)
				}
				if out, err := f.resume(t, tasks.Continuation{}); err != nil || !out.Complete || calls["start"]+calls["end"] != want {
					t.Fatal("historical phase lost scoped identity on restart", out, err, calls)
				}
			})
		}
	}
}

func TestStageBindingsDifferentScopesKeepSeparateBoundaryObligations(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	if err := storage.Atomic(filepath.Join(f.directory, "src/parser.go"), []byte("source")); err != nil {
		t.Fatal(err)
	}
	stage := value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{value.Map{"instructions": "Review the supplied source", "schedule": "both"}}}}
	f.requestOverride = func(r Request) Request {
		r.Invocation.Options["tasks"] = []any{stage, stage}
		r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{"src"}, "inputs": []any{}}, "1": value.Map{"paths": []any{}, "inputs": []any{}}}}
		return r
	}
	calls := map[string]int{}
	f.configure = func(_ *Engine, m *ManagedWorker) {
		m.Worker = workerFunc(func(_ context.Context, r Request) (Outcome, error) {
			if r.Binding == nil || r.Binding.Paths == nil {
				t.Fatal("missing boundary binding", r)
			}
			scope := "selected"
			if len(*r.Binding.Paths) == 0 {
				scope = "empty"
			}
			calls[scope+"/"+r.ReviewerPhase]++
			report := completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{}})
			raw, _ := value.Canonical(report)
			return Outcome{Complete: true, Original: raw, Report: report, Evidence: r.ID, NativeReceipt: value.Map{"taskId": r.ID, "text": string(raw), "cost": value.Map{"status": "completed"}}}, nil
		})
	}
	if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	for _, key := range []string{"selected/start", "selected/end", "empty/start", "empty/end"} {
		if calls[key] != 1 {
			t.Fatal("different scoped obligations shared completion", calls)
		}
	}
}

func TestStageBindingsEmptyInputSelectionRetainsBodyReportsForEndReviewers(t *testing.T) {
	t.Parallel()
	for _, schedule := range []string{"end", "both"} {
		t.Run(schedule, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.requestOverride = func(r Request) Request {
				r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{value.Map{"instructions": "Review the body evidence", "schedule": schedule}}}}}
				r.Inputs = value.Map{"foreign": "unselected", "task_dependencies": value.Map{"1": []any{"0"}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{}}, "1": value.Map{"paths": []any{}, "inputs": []any{}}}}
				return r
			}
			bodyCalls, endCalls := 0, 0
			f.configure = func(_ *Engine, m *ManagedWorker) {
				m.Worker = workerFunc(func(_ context.Context, r Request) (Outcome, error) {
					report := completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{}})
					if r.ReviewerPhase == "" {
						bodyCalls++
						report["body_evidence"] = "body implementation report"
					} else if r.ReviewerPhase == "end" {
						endCalls++
						found := false
						for _, raw := range value.List(r.Inputs["review_context"]) {
							dependency := value.Obj(raw)
							if dependency["id"] == f.id+"/0" && value.Obj(dependency["report"])["body_evidence"] == "body implementation report" {
								found = true
							}
						}
						if !found || r.Inputs["foreign"] != nil {
							t.Fatal("empty selection discarded mandatory body reports or retained unselected evidence", r.Inputs)
						}
					}
					raw, _ := value.Canonical(report)
					return Outcome{Complete: true, Original: raw, Report: report, Evidence: r.ID, NativeReceipt: value.Map{"taskId": r.ID, "text": string(raw), "cost": value.Map{"status": "completed"}}}, nil
				})
			}
			if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete || bodyCalls != 1 || endCalls != 1 {
				t.Fatal(out, err, bodyCalls, endCalls)
			}
			if out, err := f.resume(t, tasks.Continuation{}); err != nil || !out.Complete || bodyCalls != 1 || endCalls != 1 {
				t.Fatal("restart replayed original body/boundary work", out, err, bodyCalls, endCalls)
			}
		})
	}
}

// SDK backends run in controller goroutines. Return fixture failures to the
// caller so the orchestrator can finish its handle and retain terminal evidence.
func scopedFixtureBackend(next agents.Backend, path, requiredRole string, selected func(value.Map) bool, after func() error) leafBackend {
	return leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
		index := strings.IndexByte(r.Prompt, '{')
		if index < 0 {
			return agents.Response{}, errors.New("fixture prompt missing")
		}
		payload, err := value.Object([]byte(r.Prompt[index:]))
		if err != nil {
			return agents.Response{}, err
		}
		if selected(payload) {
			if requiredRole != "" && payload["role"] != requiredRole {
				return agents.Response{}, errors.New("fixture must bypass decision-query traversal")
			}
			read := false
			for _, tool := range r.Agent.Tools {
				if tool.Name == "read_file" {
					args, err := json.Marshal(value.Map{"path": path})
					if err != nil {
						return agents.Response{}, err
					}
					if _, err := tool.Execute(ctx, args); err != nil {
						return agents.Response{}, err
					}
					read = true
				}
			}
			if !read {
				return agents.Response{}, errors.New("native fixture did not consume the readable scoped source")
			}
		}
		out, err := next.Run(ctx, r, nil)
		if err == nil && selected(payload) && after != nil {
			err = after()
		}
		return out, err
	})
}

func breakScopedTraversal(directory, file string) error {
	if err := os.Symlink("absent-target", filepath.Join(directory, "dangling")); err != nil {
		return err
	}
	return os.WriteFile(file, []byte("edited readable sibling"), 0600)
}

func TestStageBindingsSDKFixtureFailuresReturnBeforeCallerDeadline(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"missing read assertion", "role assertion", "symlink fault", "write fault"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			f := newNativeContinuationFixture(t)
			file := filepath.Join(f.directory, "selected/a.go")
			if err := storage.Atomic(file, []byte("original source")); err != nil {
				t.Fatal(err)
			}
			w := f.worker()
			w.Tools = func(r Request) ([]agents.Tool, error) {
				if failure == "missing read assertion" {
					return nil, nil
				}
				return ScopedRepositoryTools(f.directory, false, r)
			}
			role, want := "verifier", "did not consume"
			var after func() error
			switch failure {
			case "role assertion":
				role, want = "reviewer", "must bypass decision-query"
			case "symlink fault":
				// Keep the admitted scope readable; only the backend callback's
				// attempt to create a symlink at this occupied path must fail.
				if err := storage.Atomic(filepath.Join(f.directory, "selected/dangling"), []byte("occupied destination")); err != nil {
					t.Fatal(err)
				}
				want = "file exists"
				after = func() error { return breakScopedTraversal(filepath.Dir(file), file) }
			case "write fault":
				want = "no such file or directory"
				after = func() error {
					return breakScopedTraversal(filepath.Dir(file), filepath.Join(f.directory, "absent/a.go"))
				}
			}
			w.Backend = scopedFixtureBackend(w.Backend, "selected/a.go", role, func(value.Map) bool { return true }, after)
			paths := []string{"selected"}
			r := Request{ID: f.id + "/0", Role: "verifier", Invocation: config.Invocation{Skill: "dk-workflows:dk-commit-message", Options: value.Map{}}, Binding: &StageBinding{Paths: &paths}}
			out, err := w.Execute(ctx, r)
			if err == nil || !strings.Contains(err.Error(), want) || ctx.Err() != nil || out.Complete || !value.Text(out.NativeReceipt["taskId"]) {
				t.Fatal("fixture failure did not complete SDK producer normally before its local deadline", out, err, ctx.Err())
			}
		})
	}
}

func TestStageBindingsNonPRSDKRejectsDanglingDescendantsAtEveryBoundary(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"admission", "reuse", "acceptance"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			f := newNativeContinuationFixture(t)
			f.completeAll = true
			file := filepath.Join(f.directory, "selected", "a.go")
			if err := storage.Atomic(file, []byte("original source")); err != nil {
				t.Fatal(err)
			}
			breakTraversal := func() error {
				return breakScopedTraversal(filepath.Join(f.directory, "selected"), file)
			}
			run := func() (Outcome, error) {
				w := f.worker()
				w.Tools = func(r Request) ([]agents.Tool, error) { return ScopedRepositoryTools(f.directory, false, r) }
				var after func() error
				if boundary == "acceptance" {
					after = breakTraversal
				}
				w.Backend = scopedFixtureBackend(w.Backend, "selected/a.go", "", func(value.Map) bool { return true }, after)
				e := Engine{Config: f.loader, Lifecycle: f.control, Worker: w, Freshness: func(ctx context.Context, r Request) (tasks.Capture, error) {
					return w.ContinuationCapture(ctx, r, "fixture-external-runtime-contract")
				}}
				r := lifecyclePlan(f.id)
				r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-commit-message"}}
				r.Inputs = value.Map{"task_bindings": value.Map{"0": value.Map{"paths": []any{"selected"}, "inputs": []any{}}}}
				return e.Execute(ctx, r)
			}
			if boundary == "admission" {
				if err := breakTraversal(); err != nil {
					t.Fatal(err)
				}
			}
			out, err := run()
			if boundary == "reuse" {
				if err != nil || !out.Complete || f.calls[f.id+"/0"] != 1 {
					t.Fatal(out, err, f.calls)
				}
				original := lifecycleTasks(t, out)[0].NativeEvidence
				if err := breakTraversal(); err != nil {
					t.Fatal(err)
				}
				if err := f.control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				out, err = run()
				w := f.worker()
				if err := w.validateEvidence(ctx, f.id+"/0", original); err != nil {
					t.Fatal("rejected reuse damaged its immutable native original", err)
				}
			}
			if err == nil || out.Complete || !errors.Is(err, os.ErrNotExist) || lifecycleTasks(t, out)[0].Reused {
				t.Fatal("partial directory traversal admitted stale native work", out, err)
			}
			wantCalls := 1
			if boundary == "admission" {
				wantCalls = 0
			}
			if f.calls[f.id+"/0"] != wantCalls {
				t.Fatal("traversal error replayed native execution", f.calls)
			}
			if boundary == "acceptance" {
				leaf := lifecycleTasks(t, out)[0]
				ref, err := tasks.NativeReceiptReference(ctx, f.loc, leaf.ID, leaf.Evidence, leaf.Original, leaf.NativeReceipt)
				if err != nil {
					t.Fatal("stale acceptance lost returned native bytes/receipt", err)
				}
				if _, err := tasks.ValidateNativeReceipt(ctx, f.loc, leaf.ID, ref); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStageBindingsNonPRCaptureDistinguishesMissingRootFromBrokenRoot(t *testing.T) {
	t.Parallel()
	f := newNativeContinuationFixture(t)
	paths := []string{"selected"}
	r := Request{ID: "missing-source", Role: "verifier", Binding: &StageBinding{Paths: &paths}}
	w := f.worker()
	captured, err := w.ContinuationCapture(context.Background(), r, "fixture-external-runtime-contract")
	if err != nil || !captured.Cacheable || captured.Fingerprint == "" {
		t.Fatal("genuinely absent selected root was rejected", captured, err)
	}
	if err := os.Symlink("absent-target", filepath.Join(f.directory, "selected")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ContinuationCapture(context.Background(), r, "fixture-external-runtime-contract"); err == nil {
		t.Fatal("existing dangling selected root was treated as absent")
	}
}
