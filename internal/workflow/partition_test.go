package workflow

import (
	"context"
	"errors"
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

func TestPartitionPolicy(t *testing.T) {
	t.Parallel()
	policy := value.Map{"enabled": true}
	snapshot := value.Map{"context": "original", "saved": value.Map{"policy": policy}, "base": "main", "default": "main", "threshold_reached": false, "options": value.Map{"split_related": "manual", "evacuate_unrelated": "automatic"}}
	proposal := value.Map{"context": "original", "behavior": "split_related", "reason": "independent"}
	check := func(want string) {
		mode, err := partitionMode(snapshot, proposal)
		if mode != want || (err == nil) != (want != "") {
			t.Fatal(mode, err)
		}
	}
	check("")
	snapshot["threshold_reached"] = true
	check("manual")
	bound := bindPartition(Request{Inputs: value.Map{"pr_partition": snapshot}})
	if err := bound.Validate(value.Map{"partition": proposal}); err == nil {
		t.Fatal("split with no boundaries")
	}
	if err := bound.Validate(value.Map{"partition": value.Merge(proposal, value.Map{"behavior": "retain"})}); err != nil {
		t.Fatal(err)
	}
	proposal["behavior"] = "evacuate_unrelated"
	check("automatic")
	policy["instructions"] = "Only move documentation"
	check("")
	proposal["application"] = "Only documentation changes moved"
	check("automatic")
	policy["enabled"] = false
	check("")
	proposal["behavior"] = "retain"
	check("retain")
	proposal["context"] = "stale"
	check("")
}

func TestPartitionPublication(t *testing.T) {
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
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		git("add", ".")
		git("-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--no-gpg-sign", "-qm", file)
		return git("rev-parse", "HEAD")
	}
	base := commit("before")
	git("switch", "-qc", "topic")
	commit("keep")
	head := commit("move")
	git("push", "-q", remote, "main", "topic")
	git("rm", "move")
	git("-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--no-gpg-sign", "-qm", "cleanup")
	cleanup := git("rev-parse", "HEAD")
	git("switch", "-qc", "component", "main")
	component := commit("move")
	ref := func(name string) string { return git("--git-dir="+remote, "rev-parse", "refs/heads/"+name) }
	pr := "https://github.com/o/r/pull/1"
	child := "https://github.com/o/r/pull/2"
	loc := storage.Locations{Home: t.TempDir()}
	journal, err := publication.New(loc, dir)
	if err != nil {
		t.Fatal(err)
	}
	sends := 0
	var draft value.Map
	actor := 1
	api := decisionAPI(func(_ context.Context, m, path string, body value.Map) (any, error) {
		if m == "POST" && path == "repos/o/r/pulls" {
			sends++
			ops, err := journal.Operations(pr)
			if err != nil || len(ops) != 2 || body["draft"] != true || ref("topic") != head {
				t.Fatal(ops, body, err)
			}
			draft = body
			return value.Map{"number": 2, "id": 42, "html_url": child}, errors.New("dropped response")
		}
		if m != "GET" {
			t.Fatal(m, path)
		}
		repo := value.Map{"full_name": "o/r", "default_branch": "main", "permissions": value.Map{"push": true}}
		switch path {
		case "user":
			return value.Map{"id": actor}, nil
		case "repos/o/r":
			return repo, nil
		case "repos/o/r/pulls/1", "repos/o/r/pulls/2":
			n, url, branch, title, text := 1, pr, "topic", "Source", "body"
			if path == "repos/o/r/pulls/2" {
				n, url, branch, title, text = 2, child, "component", value.String(draft["title"]), value.String(draft["body"])
			}
			return value.Map{"html_url": url, "number": n, "state": "open", "title": title, "body": text, "draft": true, "merged": false, "user": value.Map{"id": 1}, "base": value.Map{"sha": base, "ref": "main", "repo": repo}, "head": value.Map{"sha": ref(branch), "ref": branch, "repo": repo}}, nil
		}
		if name, ok := strings.CutPrefix(path, "repos/o/r/git/ref/heads/"); ok {
			return value.Map{"object": value.Map{"sha": ref(name)}}, nil
		}
		if strings.Contains(path, "per_page=100&page=1") {
			return []any{}, nil
		}
		return nil, fmt.Errorf("unexpected endpoint %s", path)
	})
	r := Runtime{Locations: loc, Engine: &Engine{Config: config.Loader{Locations: loc}}, PR: pr, Repository: "github.com/o/r", Directory: dir, API: api}
	snapshot, err := r.Partition(ctx, nil, nil)
	if err != nil || value.Int(snapshot["added_lines"]) != 2 {
		t.Fatal(snapshot, err)
	}
	part := value.Map{"reason": "Separate docs", "validation": "checked tree", "ownership": "original author", "head": component, "branch": "component", "base": "main", "title": "Component", "body": "Moved from " + pr}
	last := value.Map{"reason": "Keep remaining change", "validation": "checked remaining work", "ownership": "original author", "head": cleanup, "branch": "topic", "base": "main"}
	proposal := value.Map{"context": snapshot["context"], "behavior": "evacuate_unrelated", "reason": "unrelated docs", "parts": []any{part, last}}
	local := value.Obj(value.Clone(proposal))
	for i, raw := range value.List(local["parts"]) {
		row := value.Obj(raw)
		delete(row, "head")
		row["paths"] = []any{[]string{"move", "keep"}[i]}
		row["message"] = []string{"Move docs", "Keep implementation"}[i]
	}
	prepared, err := r.PreparePartition(ctx, nil, local)
	if err != nil || git("rev-parse", "HEAD") != component || git("status", "--porcelain") != "" {
		t.Fatal(prepared, err)
	}
	if _, err := r.Partition(ctx, nil, prepared); err != nil {
		t.Fatal(err)
	}
	part["validation"] = value.Map{"head": component, "tree": git("rev-parse", component+"^{tree}"), "command": "pytest tests", "output": partitionJUnit}
	plan, err := r.Partition(ctx, nil, proposal)
	if err != nil {
		t.Fatal(err)
	}
	decline := func(id string) {
		t.Helper()
		op := value.Map{"domain": "pr-partition", "scope": "pr", "action": "decline", "source": "operator", "reason": "Keep changes together", "behavior": proposal["behavior"], "action_id": id}
		admission, err := r.Engine.Config.PrepareBatchForPR("decline-"+id, "Decline proposal", r.Repository, "", pr, []any{op})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = r.Engine.Config.Admit(ctx, admission); err != nil {
			t.Fatal(err)
		}
	}
	alternate := value.Obj(value.Clone(proposal))
	value.Obj(value.List(alternate["parts"])[0])["branch"] = "other-candidate"
	other, err := r.Partition(ctx, nil, alternate)
	if err != nil {
		t.Fatal(err)
	}
	decline(value.String(other["action_id"]))
	if _, err = r.Partition(ctx, nil, alternate); err == nil || !strings.Contains(err.Error(), "previously declined") {
		t.Fatal("declined candidate accepted", err)
	}
	current, err := r.Partition(ctx, nil, proposal)
	if err != nil || current["digest"] != plan["digest"] {
		t.Fatal("unrelated decline invalidated plan", current, err)
	}
	raw := value.Map{"pr": pr, "head": head, "base": base, "target": base, "kind": "partition-pr", "proposal": proposal, "plan_digest": plan["digest"], "authorize_partition": true}
	if _, err := explicitPublicationPayload(pr, raw); err != nil {
		t.Fatal(err)
	}
	run := func() (Outcome, error) { return r.publishPartition(ctx, Request{ID: "owned"}, raw, journal) }
	actor = 2
	if _, err := run(); err == nil || sends != 0 {
		t.Fatal("foreign actor", err)
	}
	actor = 1
	if _, err := run(); err == nil || sends != 1 || ref("topic") != head {
		t.Fatal("lost draft response", sends, err)
	}
	draft["title"] = "externally changed"
	if _, err := run(); err == nil || sends != 1 || ref("topic") != head {
		t.Fatal("changed child must block cleanup", err)
	}
	draft["title"] = "Component"
	for range 2 {
		out, err := run()
		if err != nil || !out.Complete || len(value.List(out.Report["checks"])) != 2 || !value.Equal(out.Report["checks"], plan["checks"]) || sends != 1 || ref("topic") != cleanup || ref("component") != component || git("rev-parse", value.String(out.Report["recovery"])) != head {
			t.Fatal(out, err)
		}
	}
	draft["body"] = "changed after cleanup"
	if _, err := run(); err == nil {
		t.Fatal("stale child metadata accepted on restart")
	}
	draft["body"] = part["body"]
	git("--git-dir="+remote, "update-ref", "refs/heads/component", base, component)
	if _, err := run(); err == nil {
		t.Fatal("moved child branch accepted on restart")
	}
	git("--git-dir="+remote, "update-ref", "refs/heads/component", component, base)
	recovery := "refs/dk-workflows/partition/" + value.MustDigest(raw)
	git("update-ref", recovery, base, head)
	if _, err := run(); err == nil || git("rev-parse", recovery) != base {
		t.Fatal("changed recovery ref accepted or overwritten")
	}
	git("update-ref", recovery, head, base)
	if out, err := run(); err != nil || !out.Complete || sends != 1 || ref("topic") != cleanup {
		t.Fatal("failed to reconcile recovered split", err, sends)
	}
}

func TestPartitionLegacyContext(t *testing.T) {
	t.Parallel()
	prior := value.Map{"policy": value.Map{"enabled": true, "instructions": nil}, "revision": "absent", "declines": []any{}, "history": nil}
	legacy := value.MustDigest(value.Map{"head": "original", "saved": prior})
	current := value.Map{"head": "original", "context": "new", "saved": value.Merge(prior, value.Map{"history": []any{}, "fingerprint": "current"})}
	proposal := value.Map{"context": legacy}
	acceptPriorPartitionContext(current, proposal)
	if current["context"] != legacy {
		t.Fatal("unchanged original context rejected")
	}
	current["head"], current["context"] = "changed", "new"
	acceptPriorPartitionContext(current, proposal)
	if current["context"] != "new" {
		t.Fatal("accepted legacy proposal after head change")
	}
}

const partitionJUnit = `<testsuite tests="1" failures="0" errors="0"><testcase classname="api" name="query"/></testsuite>`

func TestPartitionCheck(t *testing.T) {
	t.Parallel()
	boundary := value.Map{"head": "a", "tree": "b"}
	original := value.Map{"head": "a", "tree": "b", "command": "pytest", "output": partitionJUnit}
	got, err := partitionCheck(t.Context(), boundary, original)
	if err != nil || got["source"] != "caller_report" || len(value.List(got["tests"])) != 1 || got["output_sha256"] != value.Hash([]byte(partitionJUnit)) {
		t.Fatal(got, err)
	}
	note, err := partitionCheck(t.Context(), boundary, "checked tree")
	if err != nil || note["source"] != "caller_note" || note["tests"] != nil {
		t.Fatal(note, err)
	}
	for _, bad := range []value.Map{{"head": "old"}, {"tree": "wrong"}, {"output": "PASS"}, {"output": `<testsuite tests="1"><testcase name="bad"><failure/></testcase></testsuite>`}, {"output": `<testsuite tests="1"><testcase name="bad"><skipped/></testcase></testsuite>`}, {"command": ""}, {"trusted": true}} {
		if _, err = partitionCheck(t.Context(), boundary, value.Merge(original, bad)); err == nil {
			t.Fatal(bad)
		}
	}
}
