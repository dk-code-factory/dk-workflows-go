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
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type liveCIFixture struct {
	loc                                                 storage.Locations
	directory, id, disposition                          string
	control                                             *tasks.Workflow
	reads, attempts, siblings, descendants, inspections int
	finishSibling                                       bool
}

func newLiveCIFixture(t *testing.T) *liveCIFixture {
	t.Helper()
	f := &liveCIFixture{loc: storage.Locations{Home: t.TempDir()}, directory: t.TempDir(), id: tasks.ID(), disposition: "success"}
	var err error
	f.control, err = tasks.CreateWorkflow(context.Background(), f.loc, f.id, "")
	if err != nil {
		t.Fatal(err)
	}
	// A current success is observable even after the retained wait window expires;
	// pending reruns must not replenish that window or sleep in this fixture.
	o, err := ci.Open(f.loc, f.directory, "https://github.com/o/r/pull/1", strings.Repeat("a", 40), ci.Options{Timeout: time.Second, Clock: func() time.Time { return time.Now().Add(-time.Hour) }})
	if err != nil {
		t.Fatal(err)
	}
	o.Close()
	return f
}
func (f *liveCIFixture) request() Request {
	r := lifecyclePlan(f.id)
	r.Invocation.Options["tasks"] = []any{
		value.Map{"skill": "dk-workflows:dk-config"},
		value.Map{"skill": "dk-workflows:dk-ci", "options": value.Map{"max_pending_extensions": 0, "no_checks_grace_seconds": 0}},
		value.Map{"skill": "test:sibling", "role": "reviewer"},
		value.Map{"skill": "test:descendant", "role": "verifier"},
	}
	r.Inputs = value.Map{"task_dependencies": value.Map{"0": []any{}, "1": []any{}, "2": []any{}, "3": []any{"1", "2"}}}
	return r
}
func (f *liveCIFixture) run(ctx context.Context) (Outcome, error) {
	// A resumed workflow sees a new attempt. Rechecks inside one execution see the same jobs.
	f.attempts++
	head := strings.Repeat("a", 40)
	e := &Engine{Config: config.Loader{Locations: f.loc}, Repository: "github.com/o/r", Lifecycle: f.control, Freshness: func(context.Context, Request) (tasks.Capture, error) {
		return tasks.Capture{Cacheable: true, Fingerprint: "unchanged"}, nil
	}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		if strings.HasSuffix(r.ID, "/2") {
			f.siblings++
			if !f.finishSibling {
				return Outcome{}, errors.New("sibling needs retry")
			}
		}
		if strings.HasSuffix(r.ID, "/3") {
			f.descendants++
		}
		return complete(r, value.Map{}), nil
	})}
	runtime := Runtime{Engine: e, Locations: f.loc, Directory: f.directory, Repository: e.Repository, PR: "https://github.com/o/r/pull/1", API: decisionAPI(func(_ context.Context, _, path string, _ value.Map) (any, error) {
		switch {
		case path == "repos/o/r/pulls/1":
			return handlerPull(head), nil
		case path == "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case path == "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case strings.Contains(path, "/check-runs?"):
			f.reads++
			if f.disposition == "unavailable" {
				return nil, errors.New("GitHub unavailable")
			}
			checks := []any{}
			if f.disposition != "missing" && f.disposition != "missing required" {
				status := "completed"
				if f.disposition == "pending" {
					status = "in_progress"
				}
				checks = append(checks, value.Map{"id": 2 * f.attempts, "head_sha": head, "name": "required-test", "status": status, "conclusion": f.disposition, "html_url": fmt.Sprintf("https://github.com/o/r/actions/runs/1/attempts/%d", f.attempts)})
			}
			if f.disposition != "missing" {
				checks = append(checks, value.Map{"id": 2*f.attempts + 1, "head_sha": head, "name": "other-test", "status": "completed", "conclusion": "success"})
			}
			return value.Map{"total_count": len(checks), "check_runs": checks}, nil
		case strings.Contains(path, "/status?"):
			return value.Map{"total_count": 0, "statuses": []any{}}, nil
		default:
			return nil, fmt.Errorf("unexpected API path %s", path)
		}
	})}
	runtime.Bind()
	e.BeforeLeaf, e.AfterLeaf = nil, nil
	inspect := e.Handlers["dk-workflows:dk-config"]
	e.Handlers["dk-workflows:dk-config"] = func(ctx context.Context, r Request) (Outcome, error) { f.inspections++; return inspect(ctx, r) }
	return e.Execute(ctx, f.request())
}
func TestLifecycleCIReobservesSameHeadBeforeDescendants(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{"failure", "cancelled", "pending", "missing", "missing required", "skipped", "neutral", "unavailable", "success"} {
		t.Run(disposition, func(t *testing.T) {
			t.Parallel()
			f := newLiveCIFixture(t)
			ctx := context.Background()
			if out, err := f.run(ctx); err == nil || out.Complete || f.reads != 2 || f.descendants != 0 {
				t.Fatal(out, err, f)
			}
			original, err := storage.Read(filepath.Join(f.control.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			originalRow := value.Obj(value.Obj(original["tasks"])[f.id+"/1"])
			originalResult := value.Obj(originalRow["result"])
			f.disposition, f.finishSibling = disposition, true
			if err = f.control.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			out, err := f.run(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}))
			expectedReads := 3
			if disposition == "success" || disposition == "neutral" || disposition == "skipped" || disposition == "missing required" {
				expectedReads++
			}
			if f.reads != expectedReads || f.siblings != 2 || f.inspections != 1 {
				t.Fatal("missing live read or duplicate retained work", f)
			}
			if disposition == "success" {
				if err != nil || !out.Complete || f.descendants != 1 {
					t.Fatal(out, err, f)
				}
			} else {
				if err == nil || out.Complete || f.descendants != 0 {
					t.Fatal("stale CI released descendant", out, err, f)
				}
				f.disposition = "success"
				if err = f.control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				if out, err = f.run(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true})); err != nil || !out.Complete || f.descendants != 1 || f.siblings != 2 || f.inspections != 1 {
					t.Fatal(out, err, f)
				}
			}
			raw, err := os.ReadFile(filepath.Join(f.control.Root, "outcomes", value.String(originalResult["file"])))
			if err != nil || value.Hash(raw) != originalResult["hash"] {
				t.Fatal("historical CI evidence lost", err)
			}
			retained, err := storage.Read(filepath.Join(f.control.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			row := value.Obj(value.Obj(retained["tasks"])[f.id+"/1"])
			if len(value.List(row["attempts"])) < 1 || value.Int(row["retries"]) != 0 {
				t.Fatal("CI observation history/budget reset", row)
			}
		})
	}
}
func TestManagerTerminalCIRequiresCurrentObservation(t *testing.T) {
	t.Parallel()
	for _, gap := range []bool{false, true} {
		t.Run(fmt.Sprint(gap), func(t *testing.T) {
			t.Parallel()
			f := newLiveCIFixture(t)
			f.finishSibling = true
			ctx := context.Background()
			runner := func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
				f.id = id
				var err error
				f.control, err = tasks.OpenWorkflow(f.loc, id, in.Directory)
				if err != nil {
					return nil, err
				}
				out, err := f.run(ctx)
				raw, _ := json.Marshal(out)
				m, decodeErr := value.Object(raw)
				return m, errors.Join(err, decodeErr)
			}
			m, err := plugin.New(ctx, f.loc, runner)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				closing, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if err := m.Close(closing); err != nil {
					t.Error(err)
				}
			})
			row, err := m.Start(ctx, plugin.Input{Skill: "dk-workflows:dk-pr-fix", Directory: f.directory, Options: f.request().Invocation.Options, Inputs: f.request().Inputs})
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(row["id"])
			wait := func() value.Map {
				t.Helper()
				waiting, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				row, err := m.Wait(waiting, id, 5*time.Second)
				if err != nil || row["state"] == "running" || row["state"] == "queued" {
					t.Fatal(row, err)
				}
				return row
			}
			if row = wait(); row["state"] != "succeeded" {
				t.Fatal(row)
			}
			// Ensure the owner has released its lock before requesting another execution.
			if err = m.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if gap {
				path := filepath.Join(f.control.Root, "run.json")
				r, err := storage.Read(path)
				if err != nil {
					t.Fatal(err)
				}
				r["state"] = "running"
				delete(r, "result")
				if err = storage.Write(path, r); err != nil {
					t.Fatal(err)
				}
			}
			m, err = plugin.New(ctx, f.loc, runner)
			if err != nil {
				t.Fatal(err)
			}
			f.disposition = "failure"
			if _, err = m.Resume(ctx, id, tasks.Continuation{Retry: true}); err != nil {
				t.Fatal(err)
			}
			if row = wait(); row["state"] == "succeeded" || f.reads != 3 || f.siblings != 1 || f.descendants != 1 || f.inspections != 1 {
				t.Fatal("terminal shortcut reused stale CI or replayed other work", row, f)
			}
		})
	}
}
