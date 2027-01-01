package workflow

import (
	"context"
	agents "github.com/dkropachev/universal-ai-sdk"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestMessageDraft(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if _, err := tasks.Git(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "Previous work")
	write("a", "one")
	git("add", "a")
	write("a", "two")
	write("b", "untracked")
	write("template", "Subject")
	git("config", "commit.template", "template")
	loc := storage.Locations{Home: t.TempDir()}
	repo := "github.com/owner/repo"
	e := &Engine{Repository: repo, Config: config.Loader{Locations: loc}, Concurrency: 1}
	r := Runtime{Directory: dir, Repository: repo, Engine: e, Locations: loc}
	message := "Update a"
	drift := false
	e.Worker = workerFunc(func(ctx context.Context, req Request) (Outcome, error) {
		changes := value.Obj(req.Inputs["changes"])
		if req.Role != "reviewer" || !value.Text(changes["staged_patch"]) || !value.Text(changes["unstaged_patch"]) || !value.Text(req.Inputs["recent_commits"]) || value.Obj(req.Inputs["template"])["text"] != "Subject" {
			t.Fatal(req.Role, req.Inputs)
		}
		if tools, err := DraftTools(req); err != nil || len(tools) == 0 {
			t.Fatal(tools, err)
		}
		if req.ID == "draft-policy" {
			return Outcome{Complete: true, Report: value.Map{"complete": true, "findings": []any{}, "policy_prompt": "Use imperative phrasing."}}, nil
		}
		if drift {
			write("b", "changed")
		}
		return Outcome{Complete: true, Report: value.Map{"complete": true, "message": message, "scope": "a", "sources": []any{"a"}, "exclusions": []any{"b unrelated"}, "findings": []any{}}}, nil
	})
	before, err := gitstate.InspectChanges(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	run := func() (value.Map, error) {
		return r.DraftMessage(ctx, "Draft for a only", "", value.Map{"max_line_length": 12})
	}
	got, err := run()
	if err != nil || got["message"] != message {
		t.Fatal(got, err)
	}
	after, err := gitstate.InspectChanges(ctx, dir)
	if err != nil || !value.Equal(before, after) {
		t.Fatal(after, err)
	}
	path, err := e.Config.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	policy := value.Map{"skill": "dk-workflows:dk-plain-english", "instructions": "Return the message policy."}
	if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{splitSkill: value.Map{"options": value.Map{"policy": policy}}}}); err != nil {
		t.Fatal(err)
	}
	if got, err = run(); err != nil || got["policy_prompt"] != "Use imperative phrasing." {
		t.Fatal(got, err)
	}
	message = "An excessively long subject"
	if _, err = run(); err == nil {
		t.Fatal("ignored maximum")
	}
	message = "Update a"
	drift = true
	if _, err = run(); err == nil {
		t.Fatal("accepted changed untracked content")
	}
}

func TestMessageDraftSDK(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := tasks.Git(t.Context(), dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	repo := "github.com/owner/repo"
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		worker := &SDKWorker{Provider: provider, Directory: dir, Config: loader, Repository: repo, Tools: DraftTools}
		worker.Backend = leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
			if len(r.Agent.Tools) != 2 {
				t.Fatal("unexpected draft tools")
			}
			for _, tool := range r.Agent.Tools {
				switch tool.Name {
				case "list_files":
				case "read_file":
					if _, err := tool.Execute(ctx, []byte(`{"path":"new"}`)); err != nil {
						t.Fatal(err)
					}
					if _, err := tool.Execute(ctx, []byte(`{"path":".git/config"}`)); err == nil {
						t.Fatal("private Git file accessible")
					}
				default:
					t.Fatal(tool.Name)
				}
			}
			return agents.Response{Text: `{"complete":true,"findings":[],"evidence":["new"],"summary":"checked","checklist":[{"id":"scope","status":"completed","evidence":["new"]},{"id":"evidence","status":"completed","evidence":["new"]},{"id":"validation","status":"completed","evidence":["new"]},{"id":"deliverables","status":"completed","evidence":["new"]}],"message":"Add new","scope":"new","exclusions":[],"sources":["new"]}`}, nil
		})
		e := &Engine{Config: loader, Repository: repo, Worker: worker, Concurrency: 1}
		r := Runtime{Engine: e, Directory: dir, Repository: repo, Locations: loader.Locations}
		got, err := r.DraftMessage(t.Context(), "Draft initial commit", "", value.Map{})
		if err != nil || got["message"] != "Add new" || got["head"] != nil {
			t.Fatal(got, err)
		}
	}
}
