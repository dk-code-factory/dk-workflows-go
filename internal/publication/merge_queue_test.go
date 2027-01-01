package publication

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestQueueGroupAndRebase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newPublicationMergeFixture()
	p := GitHubPublisher{API: gitHubAPI(f.call)}
	pull := github.Pull{Repository: "o/r", Head: f.head, BaseTip: f.base, HeadRef: "release/v1"}
	if checkReleaseMerge(ctx, "", pull) == nil {
		t.Fatal("automatic release")
	}
	synthetic := value.Map{"oid": f.commit, "tree": value.Map{"oid": f.head}, "parents": value.Map{"nodes": []any{value.Map{"oid": f.base}, value.Map{"oid": f.head}}}}
	status := value.Map{"potentialMergeCommit": synthetic, "mergeQueue": value.Map{"id": "q"}}
	if _, _, err := syntheticRevision(pull, status); err != nil {
		t.Fatal(err)
	}
	pull.BaseTip = f.commit
	if _, _, err := syntheticRevision(pull, status); err == nil {
		t.Fatal("stale synthetic target")
	}
	entry := value.Map{"id": "entry", "mergeQueue": value.Map{"id": "q"}, "state": "QUEUED"}
	status["mergeQueueEntry"] = entry
	for _, state := range []string{"QUEUED", "UNMERGEABLE"} {
		entry["state"] = state
		if progress, err := p.QueueProgress(ctx, pull, status); err != nil || progress["merged"] != false {
			t.Fatal(progress, err)
		}
	}
	entry["state"] = "AWAITING_CHECKS"
	entry["headCommit"] = value.Map{"oid": f.head}
	entry["baseCommit"] = value.Map{"oid": f.base}
	if _, err := p.QueueProgress(ctx, pull, status); err == nil {
		t.Fatal("PR head counted as group")
	}
	object := value.Map{"tree": value.Map{"sha": f.head}, "parents": []any{value.Map{"sha": f.commit}}}
	proof := value.Map{"tree": f.head, "commits": 2}
	if err := p.verifyRebase(ctx, "repos/o/r", f.base, object, proof); err != nil {
		t.Fatal(err)
	}
	proof["commits"] = 1
	if p.verifyRebase(ctx, "repos/o/r", f.base, object, proof) == nil {
		t.Fatal("wrong rebase distance")
	}
}

func TestJournaledMergeQueue(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		raw, e := tasks.Git(t.Context(), dir, args...)
		if e != nil {
			t.Fatal(e)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "-q", "-b", "main")
	if err = os.WriteFile(filepath.Join(dir, "CODEOWNERS"), []byte("* @owner\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "CODEOWNERS")
	git("-c", "commit.gpgsign=false", "-c", "user.name=fixture", "-c", "user.email=test@example.org", "commit", "-m", "base")
	policy := root + "/policy"
	if err = os.WriteFile(policy, []byte(`{"version":1,"repositories":{"o/r":{"profile":"developer","merge":{"mode":"explicit"}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	gate, err := (servicepolicy.Source{Path: policy}).Admit("github.com/o/r", dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := gate.Bind(t.Context())
	f := newPublicationMergeFixture()
	f.base = git("rev-parse", "HEAD")
	var entry any
	var sends int
	api := gitHubAPI(func(ctx context.Context, m, route string, args value.Map) (any, error) {
		query := value.String(args["query"])
		switch {
		case route == "repos/o/r/pulls/1":
			raw, e := f.call(ctx, m, route, args)
			value.Obj(value.Obj(raw)["base"])["sha"] = f.base
			return raw, e
		case query == enqueue:
			input := value.Obj(value.Obj(args["variables"])["input"])
			if input["expectedHeadOid"] != f.head || input["jump"] != false || input["pullRequestId"] != "pr" {
				t.Fatal(input)
			}
			sends++
			entry = value.Map{"id": "entry", "state": "QUEUED", "mergeQueue": value.Map{"id": "q"}, "enqueuer": value.Map{"login": "reviewer"}}
			return value.Map{"data": value.Map{"enqueuePullRequest": value.Map{"mergeQueueEntry": entry, "clientMutationId": input["clientMutationId"]}}}, nil
		case strings.Contains(query, "potentialMergeCommit"):
			synthetic := value.Map{"oid": f.commit, "tree": value.Map{"oid": f.head}, "parents": value.Map{"nodes": []any{value.Map{"oid": f.base}, value.Map{"oid": f.head}}}}
			pr := value.Map{"id": "pr", "url": f.request()["pr"], "headRefOid": f.head, "baseRefOid": f.base, "reviewDecision": nil, "mergeStateStatus": "CLEAN", "potentialMergeCommit": synthetic, "mergeQueueEntry": entry, "mergeQueue": value.Map{"id": "q", "configuration": value.Map{"mergeMethod": "SQUASH"}}}
			return value.Map{"data": value.Map{"repository": value.Map{"ref": value.Map{"name": "main", "branchProtectionRule": nil, "target": value.Map{"oid": f.base}}, "pullRequest": pr}}}, nil
		case strings.Contains(query, "reviewThreads"):
			return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": f.request()["pr"], "headRefOid": f.head, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
		case strings.Contains(route, "/reviews?"), strings.Contains(route, "/comments?"):
			return []any{}, nil
		case strings.Contains(route, f.commit+"/check-runs?"):
			return value.Map{"total_count": 0, "check_runs": []any{}}, nil
		}
		return f.call(ctx, m, route, args)
	})
	p := GitHubPublisher{API: api, Directory: dir, Authorize: func(context.Context, string, value.Map) error { return nil }}
	expected, approved, err := p.Prepare(ctx, f.request())
	if err != nil {
		t.Fatal(err)
	}
	j := journal(t)
	op, err := j.Prepare(ctx, "merge-pr", value.String(approved["pr"]), expected, approved)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		result, err := j.Execute(ctx, value.String(op["operation"]), p, i > 0)
		if err != nil || value.Obj(result["receipt"])["enqueued"] != true || sends != 1 || f.sends != 0 {
			t.Fatal(result, err, sends)
		}
	}
	entry = nil
	if _, err := j.Execute(ctx, value.String(op["operation"]), p, true); err == nil || sends != 1 {
		t.Fatal("queue removal allowed replay")
	}
}
