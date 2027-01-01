package publication

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type mergeFixture struct {
	head, base, commit    string
	actor, mergedBy       int
	required, optional    string
	allowed, merged, lost bool
	checksUnavailable     bool
	sends                 int
	body                  value.Map
}

func newPublicationMergeFixture() *mergeFixture {
	return &mergeFixture{head: strings.Repeat("a", 40), base: strings.Repeat("b", 40), commit: strings.Repeat("c", 40),
		actor: 11, mergedBy: 11, required: "success", optional: "skipped", allowed: true}
}

func (f *mergeFixture) call(_ context.Context, method, route string, args value.Map) (any, error) {
	const pr = "https://github.com/o/r/pull/1"
	switch {
	case route == "repos/o/r":
		return value.Map{"permissions": value.Map{"push": f.allowed}, "allow_squash_merge": true, "allow_merge_commit": true}, nil
	case route == "user":
		return value.Map{"id": f.actor, "login": "reviewer"}, nil
	case route == "repos/o/r/pulls/1":
		m := publicationPull(f.head, "Title", "Description")
		m["draft"], m["mergeable"], m["mergeable_state"] = false, true, "clean"
		if f.merged {
			m["merged"], m["state"], m["merge_commit_sha"], m["merged_at"] = true, "closed", f.commit, "2026-01-01T00:00:00Z"
			m["merged_by"] = value.Map{"id": f.mergedBy}
		}
		return m, nil
	case route == "repos/o/r/git/ref/heads/topic":
		return value.Map{"object": value.Map{"sha": f.head}}, nil
	case route == "repos/o/r/git/ref/heads/main":
		sha := f.base
		if f.merged {
			sha = f.commit
		}
		return value.Map{"object": value.Map{"sha": sha}}, nil
	case route == "graphql" && strings.Contains(value.String(args["query"]), "mergeStateStatus"):
		return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": pr, "headRefOid": f.head, "baseRefOid": f.base, "mergeStateStatus": "CLEAN", "state": "OPEN", "baseRefName": "main", "isDraft": false, "mergeable": "MERGEABLE", "reviewDecision": nil}}}}, nil
	case route == "graphql" && strings.Contains(value.String(args["query"]), "requiredStatusChecks"):
		return value.Map{"data": value.Map{"repository": value.Map{"ref": value.Map{"name": "main", "branchProtectionRule": value.Map{
			"requiresStatusChecks": true, "requiredStatusChecks": []any{value.Map{"context": "build", "app": value.Map{"databaseId": 42}}},
		}}}}}, nil
	case strings.Contains(route, "/check-runs?"):
		if f.checksUnavailable {
			return nil, errors.New("checks unavailable")
		}
		rows := []any{}
		for i, name := range []string{"build", "optional"} {
			conclusion := f.required
			if i == 1 {
				conclusion = f.optional
			}
			if conclusion != "" {
				rows = append(rows, value.Map{"id": i + 10, "head_sha": f.head, "name": name, "status": "completed", "conclusion": conclusion, "app": value.Map{"id": 42, "slug": "build-app"}})
			}
		}
		return value.Map{"check_runs": rows, "total_count": len(rows)}, nil
	case strings.Contains(route, "/status?"):
		return value.Map{"statuses": []any{}, "total_count": 0}, nil
	case strings.HasPrefix(route, "repos/o/r/rules/branches/main?"):
		return []any{}, nil
	case strings.HasPrefix(route, "repos/o/r/actions/runs?"):
		return value.Map{"workflow_runs": []any{}, "total_count": 0}, nil
	case method == "PUT" && route == "repos/o/r/pulls/1/merge":
		f.body = args
		f.sends++
		f.merged = true
		if f.lost {
			return nil, errors.New("merge response lost")
		}
		return value.Map{"merged": true, "sha": f.commit}, nil
	case route == "repos/o/r/git/commits/"+f.commit:
		return value.Map{"sha": f.commit, "parents": []any{value.Map{"sha": f.base}}}, nil
	default:
		return nil, errors.New("unexpected GitHub call " + method + " " + route)
	}
}

func (f *mergeFixture) request() value.Map {
	return value.Map{"kind": "merge-pr", "pr": "https://github.com/o/r/pull/1", "head": f.head, "base": f.base, "target": f.base, "method": "squash", "authorize_merge": true}
}

func TestExplicitMergeUsesCurrentChecksAndReconcilesLostResponse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newPublicationMergeFixture()
	f.lost = true
	p := GitHubPublisher{API: gitHubAPI(f.call), Authorize: func(context.Context, string, value.Map) error { return nil }}
	j := journal(t)
	expected, approved, err := p.Prepare(ctx, f.request())
	if err != nil {
		t.Fatal(err)
	}
	op, err := j.Prepare(ctx, "merge-pr", value.String(approved["pr"]), expected, approved)
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	if _, err = j.Execute(ctx, path, p, false); err == nil || f.sends != 1 || !value.Equal(f.body, value.Map{"sha": f.head, "merge_method": "squash"}) {
		t.Fatal("merge did not retain the original conditional send", f.sends, f.body, err)
	}
	f.mergedBy = 12
	if _, err = j.Execute(ctx, path, p, true); err == nil || f.sends != 1 {
		t.Fatal("credited an external merge", err, f.sends)
	}
	f.mergedBy = f.actor
	result, err := j.Execute(ctx, path, p, true)
	if err != nil || f.sends != 1 || result["status"] != "verified" || value.Obj(result["receipt"])["commit"] != f.commit {
		t.Fatal("lost response did not reconcile its original PR commit", result, err, f.sends)
	}
}

func TestExplicitMergeBlocksUnverifiedPrerequisites(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing", "skipped", "cancelled", "unavailable", "separate authority", "permission"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPublicationMergeFixture()
			p := GitHubPublisher{API: gitHubAPI(f.call), Authorize: func(context.Context, string, value.Map) error { return nil }}
			raw := f.request()
			switch name {
			case "missing":
				f.required = ""
			case "skipped", "cancelled":
				f.required = name
			case "unavailable":
				f.checksUnavailable = true
			case "separate authority":
				delete(raw, "authorize_merge")
			case "permission":
				f.allowed = false
			}
			// A passing unrelated check cannot replace the required app's check.
			f.optional = "success"
			if _, _, err := p.Prepare(context.Background(), raw); err == nil || f.sends != 0 {
				t.Fatal("accepted incomplete prerequisites", name, err, f.sends)
			}
		})
	}
}

func TestExplicitThreadObservationRequiresOriginalNumericResolver(t *testing.T) {
	t.Parallel()
	f := newPublicationMergeFixture()
	request := value.Map{"kind": "resolve-thread", "pr": "https://github.com/o/r/pull/1", "head": f.head, "thread": "thread-id", "parent": 17, "actor_id": 11, "publication_authority": value.Map{"run": "fixture"}}
	var resolver any = 12
	p := GitHubPublisher{API: gitHubAPI(func(context.Context, string, string, value.Map) (any, error) {
		return value.Map{"data": value.Map{"node": value.Map{
			"id": "thread-id", "isResolved": true, "resolvedBy": value.Map{"databaseId": resolver},
			"pullRequest": value.Map{"url": request["pr"], "headRefOid": f.head}, "comments": value.Map{"nodes": []any{value.Map{"databaseId": 17}}},
		}}}, nil
	})}
	op := value.Map{"status": "pending", "request": value.Map{"approved": request, "expected": value.Map{"thread": value.Map{"resolved": false}}}}
	if _, err := p.Observe(context.Background(), op); err == nil {
		t.Fatal("credited another actor's resolution")
	}
	resolver = nil
	if _, err := p.Observe(context.Background(), op); err == nil {
		t.Fatal("missing actor established an observed resolution")
	}
	resolver = 11
	observed, err := p.Observe(context.Background(), op)
	if err != nil || !value.Equal(value.Obj(observed)["resolved_by"], 11) {
		t.Fatal(observed, err)
	}
}

func TestMergeCommitRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newPublicationMergeFixture()
	f.lost = true
	request := f.request()
	request["method"] = "merge"
	parents := []any{value.Map{"sha": f.base}}
	tip := strings.Repeat("d", 40)
	onTarget := false
	p := GitHubPublisher{Authorize: func(context.Context, string, value.Map) error { return nil }, API: gitHubAPI(func(ctx context.Context, m, route string, args value.Map) (any, error) {
		if f.merged {
			switch route {
			case "repos/o/r/git/commits/" + f.commit:
				return value.Map{"sha": f.commit, "parents": parents}, nil
			case "repos/o/r/git/ref/heads/main":
				return value.Map{"object": value.Map{"sha": tip}}, nil
			case "repos/o/r/compare/" + f.commit + "..." + tip:
				if onTarget {
					return value.Map{"status": "ahead", "merge_base_commit": value.Map{"sha": f.commit}}, nil
				}
				return value.Map{"status": "diverged"}, nil
			}
		}
		return f.call(ctx, m, route, args)
	})}
	expected, approved, err := p.Prepare(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	j := journal(t)
	op, err := j.Prepare(ctx, "merge-pr", value.String(approved["pr"]), expected, approved)
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	if _, err := j.Execute(ctx, path, p, false); err == nil || f.sends != 1 || f.body["merge_method"] != "merge" {
		t.Fatal(err, f.sends)
	}
	if _, err := j.Execute(ctx, path, p, false); err == nil {
		t.Fatal("accepted squash in place of merge")
	}
	parents = append(parents, value.Map{"sha": f.head})
	if _, err := j.Execute(ctx, path, p, true); err == nil {
		t.Fatal("accepted commit absent from target")
	}
	onTarget = true
	for range 2 {
		result, err := j.Execute(ctx, path, p, false)
		if err != nil || result["status"] != "verified" || f.sends != 1 {
			t.Fatal(result, err, f.sends)
		}
	}
}

func TestMergeProofSourceDrift(t *testing.T) {
	t.Parallel()
	f := newPublicationMergeFixture()
	drift := false
	p := GitHubPublisher{Authorize: func(context.Context, string, value.Map) error { return nil }, API: gitHubAPI(func(ctx context.Context, m, route string, args value.Map) (any, error) {
		raw, err := f.call(ctx, m, route, args)
		if strings.Contains(route, "/check-runs?") {
			drift = true
		}
		if drift && route == "repos/o/r/pulls/1" {
			value.Obj(raw)["title"] = "Changed during CI observation"
		}
		return raw, err
	})}
	if _, _, err := p.Prepare(t.Context(), f.request()); err == nil || !drift || f.sends != 0 {
		t.Fatal(err, drift, f.sends)
	}
}

func TestMergeGraphIdentity(t *testing.T) {
	t.Parallel()
	for key, bad := range (value.Map{"state": "CLOSED", "baseRefName": "different", "isDraft": true, "mergeable": "UNKNOWN", "reviewDecision": "REVIEW_REQUIRED"}) {
		f := newPublicationMergeFixture()
		p := GitHubPublisher{Authorize: func(context.Context, string, value.Map) error { return nil }, API: gitHubAPI(func(ctx context.Context, method, route string, args value.Map) (any, error) {
			raw, err := f.call(ctx, method, route, args)
			if route == "graphql" && args["query"] == mergeStateQuery {
				status := value.Obj(value.Obj(value.Obj(value.Obj(raw)["data"])["repository"])["pullRequest"])
				status[key] = bad
			}
			return raw, err
		})}
		if _, _, err := p.Prepare(t.Context(), f.request()); err == nil || f.sends != 0 {
			t.Fatal(key, err)
		}
	}
}
