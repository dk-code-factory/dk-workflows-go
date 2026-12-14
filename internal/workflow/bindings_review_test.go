package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestStageBindingsDirectoryKnowledgeReachesWorkerAndInvalidatesDependents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	for _, name := range []string{"src/parser.go", "unrelated"} {
		if err := storage.Atomic(filepath.Join(f.directory, name), []byte("source")); err != nil {
			t.Fatal(err)
		}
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
		r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{"src"}}, "1": value.Map{"paths": []any{}}, "2": value.Map{"paths": []any{"unrelated"}}}}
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
						report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{}}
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
			report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{}}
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
