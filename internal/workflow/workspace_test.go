package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func workflowWorkspace(t *testing.T) (*gitstate.Workspace, gitstate.WorkspaceInfo, storage.Locations) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "--quiet"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "Base"}} {
		if _, err := tasks.Git(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	loc := storage.Locations{Home: t.TempDir()}
	w, err := gitstate.PrepareWorkspace(ctx, loc, strings.Repeat("d", 32), dir, value.Hash([]byte("request")))
	if err != nil {
		t.Fatal(err)
	}
	info, err := w.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return w, info, loc
}
func TestWorkspaceEngineAdmissionAndAcceptanceCoverSemanticAndControllerTasks(t *testing.T) {
	t.Parallel()
	for _, controller := range []bool{false, true} {
		t.Run(map[bool]string{false: "semantic", true: "controller"}[controller], func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, loc := workflowWorkspace(t)
			calls := 0
			execute := func(context.Context, Request) (Outcome, error) {
				calls++
				if err := os.WriteFile(filepath.Join(info.Directory, "foreign"), []byte("concurrent bytes"), 0600); err != nil {
					return Outcome{}, err
				}
				return Outcome{Complete: true, Report: value.Map{"immutable": "primary evidence"}}, nil
			}
			e := Engine{Workspace: w, Config: config.Loader{Locations: loc}, Worker: workerFunc(execute)}
			skill := "fixture:semantic"
			if controller {
				skill = "fixture:controller"
				e.Handlers = map[string]Handler{skill: execute}
			}
			request := Request{ID: "request", Invocation: config.Invocation{Skill: skill, Role: "reviewer"}}
			out, err := e.Execute(ctx, request)
			if err == nil || out.Complete || out.State != "blocked" || out.Report["immutable"] != "primary evidence" || calls != 1 {
				t.Fatal(out, err, calls)
			}
			out, err = e.Execute(ctx, request)
			if err == nil || out.Complete || calls != 1 {
				t.Fatal("foreign bytes bypassed admission", out, err, calls)
			}
			if b, _ := os.ReadFile(filepath.Join(info.Directory, "foreign")); string(b) != "concurrent bytes" {
				t.Fatal("foreign bytes discarded")
			}
		})
	}
}
func TestWorkspaceRuntimeCaptureAndValidationBoundaries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, loc := workflowWorkspace(t)
	r := Runtime{Workspace: w, Directory: info.Directory, Engine: &Engine{Config: config.Loader{Locations: loc}}}
	r.Bind()
	if r.Engine.Workspace != w {
		t.Fatal("engine workspace capability not bound")
	}
	if _, err := r.RepositoryTools(true, Request{}); err == nil {
		t.Fatal("managed edit enabled without effect controller")
	}
	if _, err := r.RepositoryTools(false, Request{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(info.Directory, "foreign"), []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.RefreshConsumedContext(ctx, Request{}); err == nil {
		t.Fatal("freshness captured foreign workspace")
	}
	for _, boundary := range []string{"ci", "semantic", "publication", "editing", "mark-ready"} {
		if _, err := r.ObserveBoundary(ctx, boundary); err == nil || !strings.Contains(err.Error(), "foreign") {
			t.Fatal(boundary, err)
		}
	}
	for _, boundary := range []string{"validation", "staging", "publication"} {
		if err := r.CheckWorkspace(ctx, boundary); err == nil {
			t.Fatal(boundary)
		}
	}
	if _, err := os.Stat(filepath.Join(info.Directory, "foreign")); errors.Is(err, os.ErrNotExist) {
		t.Fatal("gate removed foreign content")
	}
}
