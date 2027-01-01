package releases

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPinnedPullWorkflows(t *testing.T) {
	t.Parallel()
	root := os.Getenv("DK_CLIENT_FIXTURES")
	if root == "" {
		t.Skip("set DK_CLIENT_FIXTURES to pinned clients")
	}
	for lang, a := range pullAdapters {
		dir := filepath.Join(root, lang)
		for file, want := range a.Workflows {
			out, err := tasks.Git(t.Context(), dir, "rev-parse", "HEAD:.github/workflows/"+file)
			if err != nil || strings.TrimSpace(string(out)) != want {
				t.Fatal(lang, file, string(out), err)
			}
		}
		raw, err := os.ReadFile(filepath.Join(dir, a.Path))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = versionEdit(lang, string(raw), "v3.0.0"); err != nil {
			t.Fatal(err)
		}
	}
}

type releaseFixture struct {
	*fixture
	commit, stop string
	sent         []string
	extra        bool
}

func (f *releaseFixture) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	a := pullAdapters[f.language]
	repo := "scylladb/alternator-client-" + f.language
	route := strings.TrimPrefix(path, "repos/"+repo+"/")
	branch := "release/1.0.1"
	if method == "POST" {
		f.sent = append(f.sent, route)
		if f.stop == route {
			return nil, errors.New("interrupted")
		}
		switch route {
		case "git/refs":
			return value.Map{"object": value.Map{"sha": body["sha"]}, "ref": body["ref"]}, nil
		case "graphql":
			in := value.Obj(value.Obj(body["variables"])["input"])
			if in["expectedHeadOid"] != f.head || value.Obj(in["branch"])["branchName"] != branch {
				return nil, errors.New("wrong branch")
			}
			return value.Map{"data": value.Map{"createCommitOnBranch": value.Map{"clientMutationId": in["clientMutationId"], "commit": value.Map{"oid": f.commit}}}}, nil
		case "pulls":
			return value.Map{"number": 7, "head": value.Map{"sha": f.commit, "ref": body["head"]}, "base": value.Map{"sha": f.head}, "user": value.Map{"id": 12}, "html_url": "https://github.com/" + repo + "/pull/7"}, nil
		}
	}
	switch {
	case strings.HasPrefix(route, "contents/.github/workflows/"):
		file, _, _ := strings.Cut(strings.TrimPrefix(route, "contents/.github/workflows/"), "?")
		return value.Map{"type": "file", "sha": a.Workflows[file]}, nil
	case strings.HasPrefix(route, "contents/"+a.Path+"?ref="):
		src := "1.0.0\n"
		if f.language == "csharp" {
			src = "<VersionPrefix>1.0.1</VersionPrefix>\n  <VersionSuffix>dev</VersionSuffix>\n"
		}
		if strings.HasSuffix(route, f.commit) {
			src, _ = versionEdit(f.language, src, "v1.0.1")
		}
		return value.Map{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(src)), "size": len(src)}, nil
	case route == "git/ref/heads/"+branch:
		return value.Map{"object": value.Map{"sha": f.commit}}, nil
	case route == "commits/"+f.commit:
		files := []any{value.Map{"filename": a.Path, "status": "modified"}}
		if f.extra {
			files = append(files, value.Map{"filename": "other"})
		}
		return value.Map{"sha": f.commit, "parents": []any{value.Map{"sha": f.head}}, "files": files}, nil
	case strings.HasPrefix(route, "actions/workflows/release-pr.yml/runs?"):
		run := value.Map{"id": 5, "run_attempt": 1, "path": ".github/workflows/release-pr.yml", "event": "pull_request", "head_sha": f.commit, "head_branch": branch, "head_repository": value.Map{"full_name": repo}, "status": "completed", "conclusion": "success"}
		return value.Map{"total_count": 1, "workflow_runs": []any{run}}, nil
	case route == "actions/runs/5/artifacts?per_page=100":
		return value.Map{"total_count": 1, "artifacts": []any{value.Map{"name": "validated-packages-1", "id": 7, "digest": "sha256:" + strings.Repeat("f", 64), "expired": f.expired, "size_in_bytes": 504}}}, nil
	}
	return f.fixture.Call(ctx, method, path, body)
}

func candidateFixture(t *testing.T, lang string) (Controller, *releaseFixture, Request) {
	t.Helper()
	c, api, r := setup(t, lang)
	f := &releaseFixture{fixture: api, commit: strings.Repeat("b", 40)}
	c.API = f
	m, err := c.Execute(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r.Action, r.Approval, r.Version = "open", value.String(m["open_approval"]), "v1.0.1"
	return c, f, r
}
func TestReleasePull(t *testing.T) {
	t.Parallel()
	for lang := range pullAdapters {
		c, f, r := candidateFixture(t, lang)
		ctx := c.Gate.Bind(t.Context())
		for range 2 {
			receipt, err := c.Execute(ctx, r)
			if err != nil || value.Int(receipt["pull"]) != 7 || fmt.Sprint(f.sent) != "[git/refs graphql pulls]" {
				t.Fatal(lang, receipt, err, f.sent)
			}
		}
		r.Pull = 7
		p := github.Pull{URL: "https://" + r.Repository + "/pull/7", Head: f.commit, BaseTip: f.head, BaseRef: "main", HeadRef: "release/1.0.1", AuthorID: 12, Repository: strings.TrimPrefix(r.Repository, "github.com/")}
		p.HeadRepository = p.Repository
		if _, err := c.releaseProof(ctx, r, p); err != nil {
			t.Fatal(err)
		}
		f.extra = true
		if _, err := c.releaseProof(ctx, r, p); err == nil {
			t.Fatal("extra change accepted")
		}
		f.extra = false
		f.unprotected = true
		if _, err := c.releaseProof(ctx, r, p); err == nil {
			t.Fatal("unprotected environment")
		}
		f.unprotected = false
		f.expired = true
		if _, err := c.releaseProof(ctx, r, p); lang == "csharp" && err == nil {
			t.Fatal("expired artifact")
		}
	}
}
func TestReleasePullInterruption(t *testing.T) {
	t.Parallel()
	for i, step := range []string{"git/refs", "graphql", "pulls"} {
		c, f, r := candidateFixture(t, "cpp")
		f.stop = step
		for range 2 {
			if _, err := c.Execute(t.Context(), r); err == nil || len(f.sent) != i+1 {
				t.Fatal(step, err, f.sent)
			}
		}
	}
}

type recoveryFixture struct {
	*releaseFixture
	tag, started bool
	writes       int
}

func (f *recoveryFixture) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	repo := "scylladb/alternator-client-csharp"
	route := strings.TrimPrefix(path, "repos/"+repo+"/")
	switch {
	case route == "pulls/7":
		return value.Map{"number": 7, "html_url": "https://github.com/" + repo + "/pull/7", "state": "closed", "merged": true, "merged_at": "2026-12-01T00:00:00Z", "merged_by": value.Map{"id": 22}, "base": value.Map{"ref": "main", "repo": value.Map{"full_name": repo}}, "head": value.Map{"sha": f.commit}, "merge_commit_sha": f.head}, nil
	case strings.HasPrefix(route, "actions/workflows/release.yml/runs?"):
		run := value.Map{"id": 6, "run_attempt": 1, "path": ".github/workflows/release.yml", "event": "push", "head_sha": f.head, "head_branch": "main", "repository": value.Map{"full_name": repo}, "status": "completed", "conclusion": "failure"}
		return value.Map{"total_count": 1, "workflow_runs": []any{run}}, nil
	case strings.HasPrefix(route, "actions/runs/6/attempts/1/jobs?"):
		conclusion := "skipped"
		if f.started {
			conclusion = "failure"
		}
		return value.Map{"total_count": 1, "jobs": []any{value.Map{"name": "Sign and release", "status": "completed", "conclusion": conclusion}}}, nil
	case strings.HasPrefix(route, "tags?") && f.tag:
		return []any{value.Map{"name": "1.0.1"}}, nil
	case route == "actions/runs/6/artifacts?per_page=100":
		return value.Map{"total_count": 1, "artifacts": []any{value.Map{"name": "nuget-package-1", "id": 7, "digest": "sha256:" + strings.Repeat("f", 64), "expired": f.expired, "size_in_bytes": 504}}}, nil
	case route == "actions/workflows/recover-github-release.yml/dispatches":
		if !value.Equal(body["inputs"], value.Map{"release-run": "6", "release-attempt": "1"}) {
			return nil, errors.New("invalid recovery inputs")
		}
		f.writes++
		return nil, errors.New("lost response")
	}
	return f.releaseFixture.Call(ctx, method, path, body)
}
func TestReleaseRecovery(t *testing.T) {
	t.Parallel()
	c, api, r := candidateFixture(t, "csharp")
	ctx := t.Context()
	if _, err := c.Execute(ctx, r); err != nil {
		t.Fatal(err)
	}
	f := &recoveryFixture{releaseFixture: api}
	f.head = strings.Repeat("c", 40)
	c.API = f
	r.Pull, r.Action = 7, "recovery-plan"
	m, err := c.Execute(ctx, r)
	if err != nil || value.Obj(m["recovery"])["workflow"] != "release.yml" {
		t.Fatal(m, err)
	}
	f.started = true
	if _, err = c.Execute(ctx, r); err == nil {
		t.Fatal("unconfirmed partial publication")
	}
	f.tag = true
	m, err = c.Execute(ctx, r)
	if err != nil || value.Obj(m["recovery"])["workflow"] != "recover-github-release.yml" {
		t.Fatal(m, err)
	}
	r.Action, r.Approval = "recover", value.String(m["recovery_approval"])
	f.expired = true
	if _, err = c.Execute(ctx, r); err == nil || f.writes > 0 {
		t.Fatal("expired evidence")
	}
	f.expired = false
	for range 2 {
		if _, err = c.Execute(ctx, r); err == nil || f.writes != 1 {
			t.Fatal(err, f.writes)
		}
	}
}
