package workflow

import (
	"context"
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

func TestStandaloneBranchPublication(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir, remote := t.TempDir(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		b, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q", "-b", "main")
	git("init", "--bare", "-q", remote)
	git("config", "url.file://"+remote+".insteadOf", "https://github.com/o/r.git")
	commit := func(file string) string {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", ".")
		git("-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--no-gpg-sign", "-qm", file)
		return git("rev-parse", "HEAD")
	}
	base := commit("start")
	git("switch", "-qc", "topic")
	head := commit("before")
	git("push", "-q", remote, "main", "topic")
	next := commit("after")
	tree := git("rev-parse", "HEAD^{tree}")
	ref := func(name string) string { return git("--git-dir="+remote, "rev-parse", "refs/heads/"+name) }
	const pr = "https://github.com/o/r/pull/1"
	loc := storage.Locations{Home: t.TempDir()}
	j, err := publication.New(loc, dir)
	if err != nil {
		t.Fatal(err)
	}
	write := true
	offline := false
	api := decisionAPI(func(_ context.Context, m, path string, _ value.Map) (any, error) {
		if offline {
			t.Fatal("network call on historical rejection")
		}
		if m != "GET" {
			t.Fatal(m, path)
		}
		switch path {
		case "user":
			return value.Map{"id": 1}, nil
		case "repos/o/r":
			return value.Map{"permissions": value.Map{"push": write}}, nil
		case "repos/o/r/pulls/1":
			pull := handlerPull(ref("topic"))
			value.Obj(pull["base"])["sha"] = base
			return pull, nil
		}
		if name, ok := strings.CutPrefix(path, "repos/o/r/git/ref/heads/"); ok {
			return value.Map{"object": value.Map{"sha": ref(name)}}, nil
		}
		return nil, fmt.Errorf("unexpected endpoint %s", path)
	})
	r := Runtime{Locations: loc, Engine: &Engine{Config: config.Loader{Locations: loc}}, PR: pr, Repository: "github.com/o/r", Directory: dir, API: api}
	payload := value.Map{"kind": "push", "pr": pr, "head": head, "base": base, "target": base, "commit": next, "tree": tree, "branch": "topic", "create_branch": false, "authorize_push": true}
	run := func(id string, raw value.Map) error {
		t.Helper()
		out, err := r.publishBranchTo(ctx, Request{ID: id, Invocation: config.Invocation{Skill: publishSkill}}, raw, j, "file://"+remote)
		if err == nil && !out.Complete {
			t.Fatal(out)
		}
		return err
	}
	if err := run("redirect", payload); err == nil || !strings.Contains(err.Error(), "direct Git transport") {
		t.Fatal(err)
	}
	git("config", "--unset", "url.file://"+remote+".insteadOf")
	for key, bad := range map[string]any{"branch": "main", "tree": head, "commit": base, "authorize_push": false, "create_branch": true, "remote": "origin"} {
		if err := run("bad-"+key, value.Merge(payload, value.Map{key: bad})); err == nil {
			t.Fatal(key)
		}
	}
	write = false
	if err := run("denied", payload); err == nil {
		t.Fatal("permission")
	}
	write = true
	if ref("topic") != head {
		t.Fatal("unexpected push")
	}
	create := value.Merge(payload, value.Map{"branch": "new/topic", "create_branch": true})
	git("--git-dir="+remote, "config", "receive.hideRefs", "refs/heads/new/topic")
	if err := run("rejected", create); err == nil || !strings.Contains(err.Error(), "fresh_preparation_required") {
		t.Fatal(err)
	}
	git("--git-dir="+remote, "config", "--unset", "receive.hideRefs")
	offline = true
	if err := run("rejected", create); err == nil || !strings.Contains(err.Error(), "fresh_preparation_required") {
		t.Fatal(err)
	}
	offline = false
	for _, test := range []struct {
		id  string
		raw value.Map
	}{{"create", create}, {"update", payload}} {
		for range 2 {
			if err := run(test.id, test.raw); err != nil {
				t.Fatal(test.id, err)
			}
		}
		if ref(value.String(test.raw["branch"])) != next {
			t.Fatal("wrong remote tip")
		}
	}
	if err := run("stale", payload); err == nil {
		t.Fatal("stale lease")
	}
	git("--git-dir="+remote, "update-ref", "refs/heads/topic", head, next)
	if err := run("update", payload); err == nil || ref("topic") != head {
		t.Fatal("replayed after drift", err)
	}
}
