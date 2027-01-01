package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type pullApp struct {
	intakeApp
	actor      int
	head, base string
}

func (a *pullApp) Call(_ context.Context, method, path string, _ value.Map) (any, error) {
	if path == "graphql" && method == "POST" {
		return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": a.row["html_url"], "headRefOid": a.head, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
	}
	if strings.Contains(path, "?per_page=") {
		return []any{}, nil
	}
	if method != "GET" {
		return nil, errors.New("unexpected write")
	}
	switch path {
	case "user":
		return value.Map{"id": a.actor}, nil
	case "repos/o/r/pulls/3":
		return a.row, nil
	case "repos/o/r/git/ref/heads/main":
		return value.Map{"object": value.Map{"sha": a.base}}, nil
	case "repos/o/r/git/ref/pull/3/head", "repos/o/r/git/ref/heads/feature":
		return value.Map{"object": value.Map{"sha": a.head}}, nil
	}
	return nil, errors.New("unexpected route " + path)
}

func TestPolledPullWorkspace(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"incoming", "bot", "delegated"} {
		t.Run(kind, func(t *testing.T) {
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
				raw, e := tasks.Git(ctx, dir, args...)
				if e != nil {
					t.Fatal(e)
				}
				return strings.TrimSpace(string(raw))
			}
			git("init", "-q", "-b", "main")
			git("remote", "add", "origin", "https://github.com/o/r.git")
			commit := func() string {
				git("-c", "commit.gpgsign=false", "-c", "user.name=fixture", "-c", "user.email=fixture@example.org", "commit", "--allow-empty", "-m", "fixture")
				return git("rev-parse", "HEAD")
			}
			base := commit()
			git("switch", "-c", "feature")
			head := commit()
			git("switch", "main")
			actor, repo, extra := 7, "o/r", ""
			if kind == "incoming" {
				repo = "other/r"
			}
			if kind == "bot" {
				actor = 42
			}
			if kind == "delegated" {
				extra = `,"delegations":{"3":{"author":42,"branch":"feature"}}`
			}
			if err = os.WriteFile(root+"/policy", []byte(`{"version":1,"repositories":{"o/r":{"profile":"developer"`+extra+`}}}`), 0600); err != nil {
				t.Fatal(err)
			}
			f := crashFixture{root: root, loc: storage.Locations{Home: root + "/private"}}
			s := f.server(t)
			pin := value.Hash([]byte("pin"))
			if err = s.Queue.PinInstallation(ctx, fixtureRepo, dir, pin); err != nil {
				t.Fatal(err)
			}
			a := &pullApp{actor: actor, head: head, base: base}
			a.row = value.Map{"number": 3, "html_url": "https://github.com/o/r/pull/3", "user": value.Map{"id": 42}, "state": "open", "merged": false, "draft": false, "head": value.Map{"sha": head, "ref": "feature", "repo": value.Map{"full_name": repo}}, "base": value.Map{"sha": base, "ref": "main", "repo": value.Map{"full_name": "o/r"}}}
			a.changes = []github.Change{{Number: 3, State: "open", Pull: &struct{}{}, Updated: time.Now()}}
			s.App = a
			s.GitHub = func(string, string) github.API { return a }
			poll := scheduler.Poll{Repository: fixtureRepo, Directory: dir, Pin: pin}
			for range 2 {
				if _, err = s.scan(ctx, poll, 0); err != nil {
					t.Fatal(err)
				}
			}
			jobs, err := s.Queue.List(ctx, 0, 100)
			if err != nil || len(jobs) != 1 {
				t.Fatal(jobs, err)
			}
			c, err := s.Queue.Claim(ctx)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			s.Runner = func(call context.Context, id string, in plugin.Input) (value.Map, error) {
				calls++
				gate, _ := servicepolicy.Bound(call)
				if _, err := github.ObserveLifecycle(call, a, fixtureRepo, in.PR); err != nil {
					t.Error(err)
				}
				expected := "dk-workflows:dk-pr-fix"
				if kind == "incoming" {
					expected = "dk-workflows:dk-pr-review"
				}
				if in.Skill != expected || gate.Incoming() != (kind == "incoming") {
					t.Error("wrong route", in.Skill)
				}
				if (servicepolicy.Local(call, "push") != nil) != (kind == "incoming") {
					t.Error("incorrect push authority")
				}
				raw, e := tasks.Git(call, in.Directory, "rev-parse", "HEAD")
				if e != nil || strings.TrimSpace(string(raw)) != head || in.Directory == dir {
					t.Error("wrong checkout", e, string(raw))
				}
				return value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked"}}, nil
			}
			if state := s.run(ctx, c); state != "blocked" || calls != 1 {
				t.Fatal(state, calls)
			}
			if git("rev-parse", "HEAD") != base {
				t.Fatal("changed original checkout")
			}
			a.actor++
			var in plugin.Input
			if err := decode(c.Spec.Input, &in); err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := s.resolveTriggered(ctx, submission{Repository: fixtureRepo, Key: c.Spec.Key, Workflow: in}, c.Spec.Trigger); err == nil {
				t.Fatal("accepted changed actor")
			}
		})
	}
}

func TestIncomingDiscussionWake(t *testing.T) {
	t.Parallel()
	actor := value.Map{"id": 42}
	other := value.Map{"id": 78}
	review := value.Map{"user": other, "id": 1, "body": "ok", "state": "APPROVED"}
	d := value.Map{"reviews": []any{review}}
	initial := discussionWake(42, d, nil)
	d["reviews"] = []any{review, value.Map{"user": actor, "id": 2, "state": "COMMENTED"}}
	d["inline_comments"] = []any{value.Map{"id": 3, "user": actor}}
	thread := value.Map{"id": "x", "isResolved": false, "isOutdated": false, "comments": []any{value.Map{"databaseId": 3}}}
	if discussionWake(42, d, []any{thread}) != initial {
		t.Fatal("requeued own review")
	}
	thread["isResolved"] = true
	if discussionWake(42, d, []any{thread}) == initial {
		t.Fatal("missed resolution")
	}
	review["state"] = "DISMISSED"
	if discussionWake(42, d, nil) == initial {
		t.Fatal("missed dismissal")
	}
	review["state"] = "APPROVED"
	review["body"] = "edited"
	if discussionWake(42, d, nil) == initial {
		t.Fatal("missed edit")
	}
}
