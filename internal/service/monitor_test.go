package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type postMergeAPI struct {
	pullApp
	conclusion string
}

func (a *postMergeAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	switch {
	case strings.Contains(path, "/check-runs?"):
		return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 18, "name": "post-merge test", "status": "completed", "head_sha": a.base, "conclusion": a.conclusion, "app": value.Map{"id": 5, "slug": "tests"}}}}, nil
	case strings.Contains(path, "/status?"):
		return value.Map{"total_count": 0, "statuses": []any{}}, nil
	case strings.Contains(path, "/actions/runs?"):
		return value.Map{"total_count": 0, "workflow_runs": []any{}}, nil
	case strings.Contains(path, "rules/branches/"):
		return []any{}, nil
	case path == "graphql":
		return value.Map{"data": value.Map{"repository": value.Map{"ref": value.Map{"name": "main", "branchProtectionRule": nil}}}}, nil
	}
	return a.pullApp.Call(ctx, method, path, body)
}

func TestPostMergeFailureRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := root + "/repo"
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		raw, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "-q", "-b", "main")
	git("remote", "add", "origin", "https://github.com/o/r.git")
	git("-c", "commit.gpgsign=false", "-c", "user.name=test", "-c", "user.email=fixture@example.org", "commit", "--allow-empty", "-m", "fixture")
	a := &postMergeAPI{conclusion: "failure"}
	a.base = git("rev-parse", "HEAD")
	a.row = value.Map{"number": 3, "state": "closed", "merged": true, "html_url": "https://github.com/o/r/pull/3", "merged_at": "2026-01-01T00:00:00Z", "merge_commit_sha": a.base, "merged_by": value.Map{"id": 7}, "head": value.Map{"sha": strings.Repeat("d", 40)}, "base": value.Map{"ref": "main", "repo": value.Map{"full_name": "o/r"}}}
	a.changes = []github.Change{{Number: 3, State: "closed", Pull: &struct{}{}}}
	f := crashFixture{root: root, loc: storage.Locations{Home: root + "/private"}}
	s := f.server(t)
	s.GitHub = func(string, string) github.API { return a }
	s.App = a
	pin := value.Hash([]byte("pin"))
	if err = s.Queue.PinInstallation(ctx, fixtureRepo, dir, pin); err != nil {
		t.Fatal(err)
	}
	poll := scheduler.Poll{Repository: fixtureRepo, Directory: dir, Pin: pin}
	original, err := s.Queue.Submit(ctx, scheduler.Spec{Repository: fixtureRepo, PR: 3, Trigger: &scheduler.Trigger{Kind: "pull", Number: 3, Source: pin}, Policy: pin, Key: "pr", Input: value.Map{}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Queue.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Queue.Bind(ctx, c, tasks.ID()); err != nil {
		t.Fatal(err)
	}
	if err = s.Queue.TrackPull(ctx, c, 3); err != nil {
		t.Fatal(err)
	}
	if err = s.Queue.Finish(ctx, c, "succeeded"); err != nil {
		t.Fatal(err)
	}
	scan := func(enabled string) value.Map {
		if err := os.WriteFile(root+"/policy", []byte(`{"version":1,"repositories":{"o/r":{"profile":"developer","permissions":{"repair_regressions":`+enabled+`}}}}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.scan(ctx, poll, 0); err != nil {
			t.Fatal(err)
		}
		status, err := s.Queue.Handoff(ctx, original.ID)
		if err != nil {
			t.Fatal(err)
		}
		return value.Obj(status["post_merge"])
	}
	if status := scan("false"); status["result"] != "failure" || status["correction"] != "" {
		t.Fatal(status)
	}
	status := scan("true")
	if !value.Text(status["correction"]) || !value.Equal(scan("true"), status) {
		t.Fatal(status)
	}
	correction, err := s.Queue.Claim(ctx)
	if err != nil || correction.ID != status["correction"] {
		t.Fatal(correction, err)
	}
	var in plugin.Input
	if err = decode(correction.Spec.Input, &in); err != nil || in.Development.InitialPublication.Base != "main" || !strings.Contains(in.Request, a.base) {
		t.Fatal(in, err)
	}
	a.conclusion = "success"
	if current := scan("true"); current["result"] != "success" || current["correction"] != correction.ID {
		t.Fatal(current)
	}
	if _, _, _, err = s.resolveTriggered(ctx, submission{Key: correction.Spec.Key, Repository: fixtureRepo, Workflow: in}, correction.Spec.Trigger); err == nil {
		t.Fatal("admitted obsolete repair")
	}
	if watches, err := s.Queue.Watches(ctx, fixtureRepo); err != nil || len(watches) != 0 {
		t.Fatal(watches, err)
	}
}
