package workflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestStageBindingsSelectivelyInvalidateSourceAndDescendants(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"bytes", "executable mode", "rename", "unrelated source", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.finishBlocked = true
			for _, name := range []string{"a", "b", "unrelated"} {
				if err := storage.Atomic(filepath.Join(f.directory, name), []byte(name)); err != nil {
					t.Fatal(err)
				}
			}
			f.requestOverride = func(r Request) Request {
				r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-code-simplify"}, value.Map{"skill": "dk-workflows:dk-plain-english"}, value.Map{"skill": "dk-workflows:dk-asd-ste100"}}
				r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{"a"}}, "1": value.Map{"paths": []any{}}, "2": value.Map{"paths": []any{"b"}}}}
				return r
			}
			if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			before, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "bytes":
				err = os.WriteFile(filepath.Join(f.directory, "a"), []byte("changed"), 0600)
			case "executable mode":
				err = os.Chmod(filepath.Join(f.directory, "a"), 0700)
			case "rename":
				err = os.Rename(filepath.Join(f.directory, "a"), filepath.Join(f.directory, "renamed"))
			case "unrelated source":
				err = os.WriteFile(filepath.Join(f.directory, "unrelated"), []byte("changed"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			// Reopen both stores and construct a fresh engine/worker, as another session does.
			f.control, err = tasks.OpenWorkflow(f.loc, f.id, "")
			if err != nil {
				t.Fatal(err)
			}
			f.store, err = tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", "")
			if err != nil {
				t.Fatal(err)
			}
			f.definition.Store = f.store
			out, err := f.resume(t, tasks.Continuation{})
			rows := lifecycleTasks(t, out)
			changed := change == "bytes" || change == "executable mode" || change == "rename"
			if changed {
				if err == nil || rows[0].Complete || rows[1].Complete || !strings.Contains(rows[0].Error, "needs-refresh") || !strings.Contains(rows[1].Error, "blocked by dependency") {
					t.Fatal(out, err)
				}
			} else if err != nil || !out.Complete || !rows[0].Reused || !rows[1].Reused {
				t.Fatal(out, err)
			}
			if !rows[2].Reused || !rows[2].Complete || f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 || f.counts[f.id+"/2"] != 1 {
				t.Fatal(out, f.counts)
			}
			after, err := f.store.Read()
			if err != nil || !value.Equal(before, after) {
				t.Fatal("originals/claims/budgets changed on reuse or invalidation", err)
			}
		})
	}
}

func TestStageBindingsSelectedEvidenceAndEmptySelections(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"head", "base", "target", "feedback", "policy", "repository_decisions", "unrelated knowledge", "empty source"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.finishBlocked = true
			selected := "original"
			catalog := value.Map{"selected": []any{}, "unrelated": []any{value.Map{"id": "other-area", "revision": 1}}}
			f.before = func(_ context.Context, r Request) (Request, error) {
				if strings.HasSuffix(r.ID, "/0") {
					if key == "repository_decisions" || key == "unrelated knowledge" {
						commitments := catalog["selected"]
						r.Inputs = value.Merge(r.Inputs, value.Map{"repository_decisions": value.Map{"selection_fingerprint": value.MustDigest(commitments), "commitments": commitments}})
					} else if key != "empty source" {
						r.Inputs = value.Merge(r.Inputs, value.Map{key: selected})
					}
				}
				return r, nil
			}
			f.requestOverride = func(r Request) Request {
				r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{}, "inputs": []any{key}}, "1": value.Map{"paths": []any{}, "inputs": []any{}}}}
				return r
			}
			if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			before, _ := f.store.Read()
			if key == "unrelated knowledge" {
				catalog["unrelated"] = []any{value.Map{"id": "other-area", "revision": 2}}
			} else if key == "repository_decisions" {
				catalog["selected"] = []any{value.Map{"id": "newly-applicable", "revision": 1, "constraint": "keep the bounded contract"}}
			} else if key == "empty source" {
				if err := os.WriteFile(filepath.Join(f.directory, "new"), []byte("new file"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				selected = "changed"
			}
			out, err := f.resume(t, tasks.Continuation{})
			rows := lifecycleTasks(t, out)
			if key == "unrelated knowledge" || key == "empty source" {
				if err != nil || !out.Complete || !rows[0].Reused {
					t.Fatal(out, err)
				}
			} else if err == nil || rows[0].Complete || !strings.Contains(rows[0].Error, "needs-refresh") {
				t.Fatal(out, err)
			}
			if !rows[1].Complete || !rows[1].Reused || f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 {
				t.Fatal(out, f.counts)
			}
			after, _ := f.store.Read()
			if !value.Equal(before, after) {
				t.Fatal("evidence refresh changed native history")
			}
		})
	}
}

func TestStageBindingsLiveDependencyChangesPreserveIndependentOriginal(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	feedback, observations := "original feedback", 0
	f.configure = func(e *Engine, _ *ManagedWorker) {
		e.Handlers = map[string]Handler{"dk-workflows:dk-pr-feedback-read": func(_ context.Context, r Request) (Outcome, error) {
			observations++
			return complete(r, value.Map{"conversation": feedback}), nil
		}}
	}
	f.requestOverride = func(r Request) Request {
		r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-pr-feedback-read"}, value.Map{"skill": "dk-workflows:dk-code-simplify"}, value.Map{"skill": "dk-workflows:dk-plain-english"}}
		r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}, "task_bindings": value.Map{"1": value.Map{"paths": []any{}}, "2": value.Map{"paths": []any{}}}}
		return r
	}
	if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	if out, err := f.resume(t, tasks.Continuation{}); err != nil || !out.Complete || !lifecycleTasks(t, out)[1].Reused {
		t.Fatal(out, err)
	}
	feedback = "edited feedback"
	out, err := f.resume(t, tasks.Continuation{})
	rows := lifecycleTasks(t, out)
	if err == nil || rows[1].Complete || !strings.Contains(rows[1].Error, "needs-refresh") || !rows[2].Reused || observations != 3 || f.counts[f.id+"/1"] != 1 || f.counts[f.id+"/2"] != 1 {
		t.Fatal(out, err, observations, f.counts)
	}
}

func TestStageBindingsSelectedEffectivePolicy(t *testing.T) {
	t.Parallel()
	for _, unrelated := range []bool{false, true} {
		t.Run(fmt.Sprint("unrelated=", unrelated), func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.finishBlocked = true
			f.requestOverride = func(r Request) Request {
				r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-commit-message"}, value.Map{"skill": "dk-workflows:dk-plain-english"}}
				r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{}}, "1": value.Map{"paths": []any{}}}}
				return r
			}
			if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			path, err := f.definition.Config.ScopePath("")
			if err != nil {
				t.Fatal(err)
			}
			skill, options := "dk-workflows:dk-commit-message", value.Map{"body_wrap_length": 50}
			if unrelated {
				skill, options = "dk-workflows:dk-code-simplify", value.Map{"allow_untouched_code": true}
			}
			if err := storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{skill: value.Map{"options": options}}}); err != nil {
				t.Fatal(err)
			}
			out, err := f.resume(t, tasks.Continuation{})
			rows := lifecycleTasks(t, out)
			if unrelated {
				if err != nil || !rows[0].Reused {
					t.Fatal(out, err)
				}
			} else if err == nil || rows[0].Complete || !strings.Contains(rows[0].Error, "needs-refresh") {
				t.Fatal(out, err)
			}
			if !rows[1].Reused || f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 {
				t.Fatal(out, f.counts)
			}
		})
	}
}

func TestStageBindingsRuntimeChecksLivePRBeforeAcceptance(t *testing.T) {
	t.Parallel()
	for _, changed := range []string{"head", "base", "target", "feedback"} {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.finishBlocked = true
			head, base, target, body := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("b", 40), "original feedback"
			reads := 0
			runtime := Runtime{Directory: f.directory, PR: "https://github.com/o/r/pull/1", Repository: "github.com/o/r", API: decisionAPI(func(_ context.Context, _, path string, _ value.Map) (any, error) {
				switch {
				case path == "repos/o/r/pulls/1":
					reads++
					p := handlerPull(head)
					value.Obj(p["base"])["sha"] = base
					return p, nil
				case path == "repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": head}}, nil
				case path == "repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": target}}, nil
				case strings.HasPrefix(path, "repos/o/r/issues/1/comments?"):
					return []any{value.Map{"id": 1, "body": body}}, nil
				case strings.HasPrefix(path, "repos/o/r/pulls/1/reviews?"), strings.HasPrefix(path, "repos/o/r/pulls/1/comments?"):
					return []any{}, nil
				case path == "graphql":
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": "https://github.com/o/r/pull/1", "headRefOid": head, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false, "endCursor": nil}}}}}}, nil
				default:
					return nil, fmt.Errorf("unexpected endpoint %s", path)
				}
			})}
			f.before, f.definition.Refresh = runtime.RefreshStageContext, runtime.RefreshStageContext
			f.requestOverride = func(r Request) Request {
				r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{}, "inputs": []any{"head", "base", "target", "feedback"}}, "1": value.Map{"paths": []any{}, "inputs": []any{}}}}
				return r
			}
			f.configure = func(_ *Engine, managed *ManagedWorker) {
				native := managed.Worker
				managed.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
					out, err := native.Execute(ctx, r)
					if strings.HasSuffix(r.ID, "/0") {
						switch changed {
						case "head":
							head = strings.Repeat("c", 40)
						case "base":
							base = strings.Repeat("d", 40)
						case "target":
							target = strings.Repeat("e", 40)
						case "feedback":
							body = "edited feedback"
						}
					}
					return out, err
				})
			}
			out, err := f.run(tasks.Continuation{})
			rows := lifecycleTasks(t, out)
			if err == nil || rows[0].Complete || rows[0].Report["freshness"] != "needs-refresh" || !rows[1].Complete || reads < 6 {
				t.Fatal(out, err, reads)
			}
			m, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, raw := range value.Obj(m["entries"]) {
				entry := value.Obj(raw)
				if value.Obj(value.Obj(entry["components"])["task"])["id"] == f.id+"/0" {
					found = value.Obj(value.Obj(entry["claim"])["stale_result"]) != nil
				}
			}
			if !found {
				t.Fatal("live PR change discarded original claim/output", m)
			}
		})
	}
}

func TestStageBindingsDuringExecutionRetainClaimOriginalAndBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLifecycleFixture(t)
	path := filepath.Join(f.directory, "consumed")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"complete":true,"findings":[],"evidence":[]}`)
	w := &ManagedWorker{Store: f.store, Spec: f.spec, Start: tasks.StartOptions{Run: f.id, Cycle: f.id}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		if err := os.WriteFile(path, []byte("after"), 0600); err != nil {
			return Outcome{}, err
		}
		return recordManagedFixture(t, f.store, r, Outcome{Complete: true, Original: original, Report: value.Map{"complete": true, "findings": []any{}, "evidence": []any{}}, Evidence: "native-task", NativeReceipt: value.Map{"taskId": "native-task", "text": string(original), "cost": value.Map{"status": "completed"}}}), nil
	})}
	r := Request{ID: "stage", Invocation: config.Invocation{Skill: "dk-workflows:dk-code-simplify", Options: value.Map{}}}
	out, err := w.Execute(ctx, r)
	if err == nil || out.Complete || out.Report["freshness"] != "needs-refresh" {
		t.Fatal(out, err)
	}
	m, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range value.Obj(m["entries"]) {
		entry := value.Obj(raw)
		claim := value.Obj(entry["claim"])
		ref := value.Obj(claim["stale_result"])
		if claim == nil || entry["result"] != nil || len(value.List(entry["attempts"])) != 1 || ref == nil {
			t.Fatal(entry)
		}
		saved, err := storage.Read(filepath.Join(f.store.Root, "results", value.String(ref["file"])))
		if err != nil || value.MustDigest(saved) != ref["hash"] {
			t.Fatal(saved, err)
		}
		bytes, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
		if err != nil || string(bytes) != string(original) || saved["original_sha256"] != value.Hash(original) || !value.Equal(saved["native_receipt"], out.NativeReceipt) {
			t.Fatal(saved, err)
		}
	}
	before := value.Clone(m)
	if out, err := w.Execute(ctx, r); err == nil || out.Complete {
		t.Fatal("stale claim replayed", out, err)
	}
	after, _ := f.store.Read()
	if !value.Equal(before, after) {
		t.Fatal("blocked stale claim reset history or budget")
	}
}

func TestStageBindingsBrokerRestrictsReadWriteAndListings(t *testing.T) {
	t.Parallel()
	for _, empty := range []bool{false, true} {
		t.Run(map[bool]string{true: "empty", false: "selected"}[empty], func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, name := range []string{"allowed", "foreign"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			paths := []string{}
			if !empty {
				paths = append(paths, "allowed")
			}
			tools, err := ScopedRepositoryTools(dir, true, Request{Binding: &StageBinding{Paths: &paths}})
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range tools {
				switch tool.Name {
				case "read_file":
					if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"foreign"}`)); err == nil {
						t.Fatal("read escaped capture")
					}
					_, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"allowed"}`))
					if empty == (err == nil) {
						t.Fatal(empty, err)
					}
				case "list_files":
					out, err := tool.Execute(context.Background(), json.RawMessage(`{}`))
					if err != nil {
						t.Fatal(err)
					}
					files := value.List(value.Obj(out)["files"])
					if empty && len(files) != 0 || !empty && !value.Equal(files, []any{"allowed"}) {
						t.Fatal(out)
					}
				case "write_file":
					if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"foreign","content":"changed","expected_sha256":""}`)); err == nil {
						t.Fatal("write escaped scope")
					}
				}
			}
		})
	}
}

func TestStageBindingsInvalidSelectionPrecedesNativeWork(t *testing.T) {
	t.Parallel()
	for _, binding := range []any{nil, value.Map{"paths": nil}, value.Map{"paths": []any{"../outside"}}, value.Map{"paths": []any{".git/config"}}, value.Map{"paths": []any{"a", "a"}}, value.Map{"unknown": []any{}}} {
		r := lifecyclePlan("root")
		r.Inputs["task_bindings"] = value.Map{"0": binding}
		calls := 0
		e := Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Worker: workerFunc(func(context.Context, Request) (Outcome, error) { calls++; return Outcome{}, errors.New("must not run") })}
		if _, err := e.Execute(context.Background(), r); err == nil || calls != 0 {
			t.Fatal(binding, err, calls)
		}
	}
}

func TestStageBindingsRecheckCaptureBeforeNativeAdmission(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	path := filepath.Join(f.directory, "source")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	preparations := 0
	f.configure = func(_ *Engine, managed *ManagedWorker) {
		managed.Spec = func(ctx context.Context, r Request) (value.Map, error) {
			if strings.HasSuffix(r.ID, "/0") {
				preparations++
				if preparations == 2 {
					if err := os.WriteFile(path, []byte("changed after controller capture"), 0600); err != nil {
						return nil, err
					}
				}
			}
			return f.spec(ctx, r)
		}
	}
	out, err := f.run(tasks.Continuation{})
	first := lifecycleTasks(t, out)[0]
	if err == nil || first.Complete || f.counts[f.id+"/0"] != 0 || !strings.Contains(first.Error, "before native admission") {
		t.Fatal(out, err, f.counts)
	}
	m, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, raw := range value.Obj(m["entries"]) {
		entry := value.Obj(raw)
		if value.Obj(value.Obj(entry["components"])["task"])["id"] == f.id+"/0" {
			found = entry["claim"] != nil && len(value.List(entry["attempts"])) == 1
		}
	}
	if !found {
		t.Fatal("admission guard discarded its reserved native claim", m)
	}
}

func TestStageBindingsReusableAnalysisCannotAuthorizePublication(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"head", "permission"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			f.finishBlocked = true
			f.requestOverride = func(r Request) Request {
				r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{}, "inputs": []any{}}, "1": value.Map{"paths": []any{}, "inputs": []any{}}}}
				return r
			}
			if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			head, allowed, sends := strings.Repeat("a", 40), true, 0
			publisher := publication.GitHubPublisher{Authorize: func(context.Context, string, value.Map) error {
				if !allowed {
					return errors.New("current permission withdrawn")
				}
				return nil
			}, API: decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" {
					sends++
				}
				if strings.Contains(path, "/git/ref/heads/") {
					sha := head
					if strings.HasSuffix(path, "/main") {
						sha = strings.Repeat("b", 40)
					}
					return value.Map{"object": value.Map{"sha": sha}}, nil
				}
				p := handlerPull(head)
				p["title"], p["body"] = "before", "body"
				return p, nil
			})}
			expected, approved, err := publisher.Prepare(context.Background(), value.Map{"kind": "edit-pr", "pr": "https://github.com/o/r/pull/1", "head": head, "fields": value.Map{"title": "after"}})
			if err != nil {
				t.Fatal(err)
			}
			journal, err := publication.New(f.loc, "")
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := journal.Prepare(context.Background(), "edit-pr", "https://github.com/o/r/pull/1", expected, approved)
			if err != nil {
				t.Fatal(err)
			}
			if change == "head" {
				head = strings.Repeat("b", 40)
			} else {
				allowed = false
			}
			out, err := f.resume(t, tasks.Continuation{})
			if err != nil || !out.Complete || !lifecycleTasks(t, out)[0].Reused {
				t.Fatal(out, err)
			}
			if _, err := journal.Execute(context.Background(), value.String(prepared["operation"]), publisher, false); err == nil || sends != 0 {
				t.Fatal("semantic reuse bypassed live publication prerequisites", err, sends)
			}
		})
	}
}

func TestTaskSelectorAliasesNormalizeOnce(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"task_bindings", "task_dependencies"} {
		bind, selector := bindTaskDependencies, any([]any{"0"})
		if key == "task_bindings" {
			bind, selector = bindTaskBindings, value.Map{"inputs": []any{"head"}}
		}
		slots := value.Map{"1": selector}
		request := Request{ID: "run", Inputs: value.Map{key: slots}}
		bound, err := bind(request)
		if err != nil || len(value.Obj(bound.Inputs[key])) != 1 || value.Obj(bound.Inputs[key])["run/1"] == nil || slots["run/1"] != nil {
			t.Fatal(key, bound.Inputs, err)
		}
		again, err := bind(bound)
		if err != nil || !value.Equal(again.Inputs, bound.Inputs) {
			t.Fatal(key, again.Inputs, err)
		}
		slots["run/1"] = selector
		if _, err := bind(request); err == nil {
			t.Fatal("duplicate slot admitted", key)
		}
	}
}

func TestStageBindingImplicitPinsStayCurrent(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"commit_series", "feedback", "after feedback"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := suggestionRuntime(t)
			target := strings.Repeat("b", 40)
			input := "feedback"
			if field == "commit_series" {
				input = field
				for _, args := range [][]string{{"init"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-m", "Fixture"}, {"rev-parse", "HEAD"}} {
					raw, err := tasks.Git(ctx, r.Directory, args...)
					if err != nil {
						t.Fatal(err)
					}
					target = strings.TrimSpace(string(raw))
				}
			}
			api := r.API
			reads := 0
			r.API = decisionAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
				switch {
				case path == "repos/o/r/git/ref/heads/main":
					reads++
					tip := target
					// Let the target move back after collection to test the
					// snapshot itself separately from the final boundary read.
					if field == "after feedback" && reads > 4 || field != "after feedback" && reads > 2 && reads <= 4 {
						tip = strings.Repeat("c", 40)
					}
					return value.Map{"object": value.Map{"sha": tip}}, nil
				case strings.Contains(path, "/comments?"), strings.Contains(path, "/reviews?"):
					return []any{}, nil
				case path == "graphql":
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": r.PR, "headRefOid": strings.Repeat("a", 40), "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
				}
				return api.Call(ctx, method, path, body)
			})
			_, err := r.RefreshStageContext(ctx, Request{Inputs: value.Map{input: value.Map{}}, Binding: &StageBinding{Inputs: &[]string{input}}})
			want := "target_changed"
			if field == "feedback" {
				want = "PR changed between feedback and stage capture"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatal("movement during stage capture", reads, err)
			}
		})
	}
}

func TestWorktreeReadFileRejectsInvalidLineRanges(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := storage.Atomic(filepath.Join(dir, "file"), []byte("line\n")); err != nil {
		t.Fatal(err)
	}
	tools, err := RepositoryTools(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	read := validationTool(t, tools, "read_file")
	for _, args := range []string{`"offset":-1`, `"limit":-1`, `"limit":1001`, `"offset":1,"limit":9223372036854775807`} {
		if _, err := read.Execute(context.Background(), json.RawMessage(`{"path":"file",`+args+`}`)); err == nil {
			t.Fatal("accepted invalid range", args)
		}
	}
}

func TestWorktreeListFilesRejectsInvalidLimits(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tools, err := RepositoryTools(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	list := validationTool(t, tools, "list_files")
	for _, args := range []string{`{"limit":-1}`, `{"limit":10001}`} {
		if _, err := list.Execute(context.Background(), json.RawMessage(args)); err == nil {
			t.Fatal("accepted invalid list limit", args)
		}
	}
	for _, args := range []string{`{}`, `{"limit":10000}`} {
		if _, err := list.Execute(context.Background(), json.RawMessage(args)); err != nil {
			t.Fatal(args, err)
		}
	}
}
