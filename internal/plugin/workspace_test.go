package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func pluginGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	raw, err := tasks.Git(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}
func pluginWorkspaceSource(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pluginGit(t, dir, "init", "--quiet")
	pluginGit(t, dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "Base")
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return physical
}

func TestManagedWorkspaceAdmissionRestartAndImmutableRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	source := pluginWorkspaceSource(t)
	if err := os.WriteFile(filepath.Join(source, "foreign"), []byte("original user bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	var firstInput Input
	var calls atomic.Int32
	runner := func(ctx context.Context, id string, in Input) (value.Map, error) {
		call := calls.Add(1)
		if in.Directory == source || in.WorkspaceSource != source || in.WorkspaceIdentity == "" {
			return nil, errors.New("workspace not installed at runtime boundary")
		}
		if call == 1 {
			firstInput = in
		} else if in.Directory != firstInput.Directory || in.WorkspaceIdentity != firstInput.WorkspaceIdentity || in.Request != firstInput.Request {
			return nil, errors.New("restart changed workspace/assignment")
		}
		if _, err := os.Stat(filepath.Join(in.Directory, "foreign")); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("source dirt imported")
		}
		control, err := tasks.OpenWorkflow(loc, id, in.Directory)
		if err != nil {
			return nil, err
		}
		if err = control.Admit(ctx, "immutable-permissions"); err != nil {
			return nil, err
		}
		if call == 1 {
			w, err := gitstate.OpenWorkspace(loc, id, source, in.WorkspaceIdentity)
			if err != nil {
				return nil, err
			}
			before, err := gitstate.InspectWorkspace(ctx, in.Directory)
			if err != nil {
				return nil, err
			}
			if err = os.WriteFile(filepath.Join(in.Directory, "owned"), []byte("accepted fixture effect"), 0600); err != nil {
				return nil, err
			}
			after, err := gitstate.InspectWorkspace(ctx, in.Directory)
			if err != nil {
				return nil, err
			}
			if err = w.AcceptOwned(ctx, before, after, []string{"owned"}); err != nil {
				return nil, err
			}
		}
		if err = control.FinishRun(ctx, "blocked", []byte(`{"complete":false}`)); err != nil {
			return nil, err
		}
		return value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked"}}, nil
	}
	newManager := func() *Manager {
		manager, err := New(ctx, loc, runner)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := manager.Close(cleanupCtx); err != nil {
				t.Error(err)
			}
		})
		return manager
	}
	m := newManager()
	in := Input{Skill: "dk-workflows:dk-code-simplify", Request: "accepted request", Directory: source, ManagedWorkspace: true}
	row, err := m.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(row["id"])
	if row["workspace_branch"] != "dk-workflows/"+id {
		t.Fatal(row)
	}
	if result := waitTerminal(t, m, id); result["state"] != "blocked" {
		t.Fatal(result)
	}
	if err = m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	retained, err := storage.Read(filepath.Join(m.root, id, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	accepted := value.Obj(retained["input"])
	if accepted["directory"] != source || accepted["request"] != in.Request || accepted["managed_workspace"] != true {
		t.Fatal("accepted input replaced", accepted)
	}
	m = newManager()
	if _, err = m.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	if result := waitTerminal(t, m, id); result["state"] != "blocked" || calls.Load() != 2 {
		t.Fatal(result, calls.Load())
	}
	w, err := gitstate.OpenWorkspace(loc, id, source, firstInput.WorkspaceIdentity)
	if err != nil {
		t.Fatal(err)
	}
	info, err := w.Recover(ctx)
	if err != nil || len(info.Owned) != 1 || info.Directory != firstInput.Directory {
		t.Fatal(info, err)
	}
	// Subsequent foreign bytes stop admission before the runner executes again.
	if err = os.WriteFile(filepath.Join(info.Directory, "foreign-new"), []byte("concurrent"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	m = newManager()
	if _, err = m.Resume(ctx, id, tasks.Continuation{}); err == nil {
		t.Fatal("foreign work was admitted")
	}
	if calls.Load() != 2 {
		t.Fatal("runner executed against foreign content")
	}
	if b, _ := os.ReadFile(filepath.Join(source, "foreign")); string(b) != "original user bytes" {
		t.Fatal("original dirty checkout changed")
	}
}
func TestManagedWorkspaceRunnerCannotReturnSuccessAfterForeignEffect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source := pluginWorkspaceSource(t)
	m := testManager(t, func(_ context.Context, _ string, in Input) (value.Map, error) {
		if err := os.WriteFile(filepath.Join(in.Directory, "unowned"), []byte("preserve result"), 0600); err != nil {
			return nil, err
		}
		return value.Map{"complete": true, "receipt": "immutable-returned-report"}, nil
	})
	row, err := m.Start(ctx, Input{Skill: "dk-workflows:dk-code-simplify", Directory: source, ManagedWorkspace: true})
	if err != nil {
		t.Fatal(err)
	}
	result := waitTerminal(t, m, value.String(row["id"]))
	if result["state"] != "failed" || value.Obj(result["result"])["receipt"] != "immutable-returned-report" || !strings.Contains(value.String(result["error"]), "foreign") {
		t.Fatal(result)
	}
}

func TestManagedPublicationRequiresOriginalCheckout(t *testing.T) {
	t.Parallel()
	for _, skill := range []string{"dk-workflows:dk-pr-publish", "dk-workflows:dk-pr-review-post"} {
		t.Run(skill, func(t *testing.T) {
			t.Parallel()
			source := pluginWorkspaceSource(t)
			pluginGit(t, source, "remote", "add", "origin", "https://github.com/o/r.git")
			in := Input{Skill: skill, PR: "https://github.com/o/r/pull/1", Directory: source, ManagedWorkspace: true, Request: "Publish the original review", Inputs: value.Map{"publication": value.Map{"kind": "post-review"}}}
			var m *Manager
			m = testManager(t, func(ctx context.Context, id string, runtime Input) (value.Map, error) {
				if _, err := RetainedPublicationAdmission(m.locations, id, source); err == nil {
					return nil, errors.New("source checkout substituted for managed worktree")
				}
				accepted, err := RetainedPublicationAdmissionContext(ctx, m.locations, id, runtime.Directory)
				if err != nil {
					return nil, err
				}
				if accepted.Directory != source || runtime.Directory == source || accepted.Request != in.Request || !value.Equal(accepted.Inputs, in.Inputs) {
					return nil, errors.New("publication lost the original assigned inputs")
				}
				return value.Map{"complete": true}, nil
			})
			row, err := m.Start(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			if result := waitTerminal(t, m, value.String(row["id"])); result["state"] != "succeeded" {
				t.Fatal(result)
			}
		})
	}
}
