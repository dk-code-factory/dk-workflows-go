package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Reuse the managed implementation, repair and readiness fixture. The API
// below stands in for GitHub while the target and PR refs are real Git refs.
func TestRepairedIssueThroughMergeHandoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	x := smallFixFixture(t, "local")
	draft := enableDraftFixture(x)
	status, err := x.f.run(nil)
	if err != nil || draft.ready != 1 || x.creates != 1 || x.created["draft"] != false || x.f.lastDevelop.Report["ready"] != true {
		t.Fatal("issue did not reach readiness", err, status)
	}
	ready := value.Obj(value.Obj(iterationReport(status)["readiness"])["receipt"])
	head := value.String(ready["head"])
	git := func(args ...string) string {
		raw, e := tasks.Git(ctx, x.remote, args...)
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(string(raw))
	}
	if git("show", head+":first.go") != strings.TrimSpace(fixedAnswer) || git("show", head+"^:first.go") != strings.TrimSpace(brokenAnswer) {
		t.Fatal("missing published repair")
	}
	const repo = "github.com/o/r"
	const pr = "https://github.com/o/r/pull/9"
	original := x.f.apiOverride()
	base := git("rev-parse", "refs/heads/main")
	commit := ""
	sends := 0
	authorized := true
	api := issueAlternativeAPI(func(call context.Context, method, path string, body value.Map) (any, error) {
		switch {
		case path == "user":
			return value.Map{"id": 7, "login": "worker"}, nil
		case path == "repos/o/r":
			return value.Map{"permissions": value.Map{"push": authorized}, "allow_merge_commit": true}, nil
		case path == "repos/o/r/pulls/9":
			raw, err := original.Call(call, method, path, body)
			if err != nil {
				return nil, err
			}
			m := value.Obj(raw)
			m["mergeable"], m["mergeable_state"] = true, "clean"
			if commit != "" {
				m["state"], m["merged"], m["merged_at"], m["merge_commit_sha"], m["merged_by"] = "closed", true, "2026-12-18T00:00:00Z", commit, value.Map{"id": 7}
			}
			return m, nil
		case path == "graphql" && strings.Contains(value.String(body["query"]), "mergeStateStatus"):
			return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": pr, "headRefOid": head, "baseRefOid": base, "reviewDecision": "APPROVED", "mergeStateStatus": "CLEAN", "state": "OPEN", "baseRefName": "main", "isDraft": false, "mergeable": "MERGEABLE"}}}}, nil
		case path == "repos/o/r/pulls/9/merge" && method == "PUT":
			if !authorized || body["sha"] != head || body["merge_method"] != "merge" || commit != "" {
				return nil, errors.New("unexpected merge")
			}
			sends++
			commit = git("-c", "user.name=fixture", "-c", "user.email=test@example.org", "commit-tree", git("rev-parse", head+"^{tree}"), "-p", base, "-p", head, "-m", "Merge reviewed change")
			git("update-ref", "refs/heads/main", commit, base)
			return nil, errors.New("lost merge response")
		case commit != "" && path == "repos/o/r/git/commits/"+commit:
			return value.Map{"sha": commit, "parents": []any{value.Map{"sha": base}, value.Map{"sha": head}}}, nil
		}
		return original.Call(call, method, path, body)
	})
	adapter := publication.GitHubPublisher{API: api, Authorize: func(context.Context, string, value.Map) error {
		if !authorized {
			return errors.New("authority revoked")
		}
		return nil
	}}
	expected, approved, err := adapter.Prepare(ctx, value.Map{"kind": "merge-pr", "pr": pr, "head": head, "base": base, "target": base, "authorize_merge": true, "method": "merge"})
	if err != nil {
		t.Fatal(err)
	}
	j, err := publication.New(x.f.loc, x.f.last.Directory)
	if err != nil {
		t.Fatal(err)
	}
	op, err := j.Prepare(ctx, "merge-pr", pr, expected, approved)
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	authorized = false
	if _, err = j.Execute(ctx, path, adapter, false); err == nil || sends != 0 {
		t.Fatal("authority loss ignored", err)
	}
	authorized = true
	if _, err = j.Execute(ctx, path, adapter, false); err == nil || sends != 1 {
		t.Fatal("lost merge response not retained", err)
	}
	if _, err = j.Execute(ctx, path, adapter, true); err != nil || sends != 1 {
		t.Fatal("merge recovery", err)
	}
	row, err := github.MergedRevision(ctx, api, repo, 9)
	if err != nil || row["commit"] != commit || row["head"] != head {
		t.Fatal(row, err)
	}
	q, err := scheduler.Open(ctx, x.f.loc, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	job, err := q.Submit(ctx, scheduler.Spec{Repository: repo, Branch: "main", Key: "event:issue:7", Policy: value.MustDigest("policy"), Trigger: &scheduler.Trigger{Kind: "issue", Number: 7, Source: value.MustDigest(x.f.body)}, Input: value.Map{"issue": 7}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := q.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = q.Bind(ctx, c, x.f.id); err != nil {
		t.Fatal(err)
	}
	if err = q.TrackPull(ctx, c, 9); err != nil {
		t.Fatal(err)
	}
	if err = q.Finish(ctx, c, "succeeded"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = q.SaveMerge(ctx, repo, 9, row); err != nil {
			t.Fatal(err)
		}
	}
	if err = q.SaveMerge(ctx, repo, 9, value.Merge(row, value.Map{"commit": base})); err == nil {
		t.Fatal("changed original handoff")
	}
	reopened, err := scheduler.Open(ctx, x.f.loc, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	h, err := reopened.Handoff(ctx, job.ID)
	if err != nil || h["issue"] != 7 || !value.Equal(h["merged"], row) {
		t.Fatal(h, err)
	}
	if needed, err := reopened.NeedsMerge(ctx, repo, 9); needed || err != nil {
		t.Fatal(needed, err)
	}
	if _, err = x.implementationStore(t).Read(); err != nil {
		t.Fatal(err)
	}
}
