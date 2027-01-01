package publication

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const mergeStateQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){url headRefOid baseRefOid baseRefName state isDraft mergeable mergeStateStatus reviewDecision}}}`

func (p GitHubPublisher) mergeProof(ctx context.Context, request value.Map, pull github.Pull) (value.Map, error) {
	if request["authorize_merge"] != true || request["method"] != "merge" && request["method"] != "squash" && request["method"] != "rebase" {
		return nil, errors.New("merge requires separate explicit authorization and a supported method")
	}
	if pull.Draft {
		return nil, errors.New("merge requires an open non-draft PR")
	}
	repoRoute := "repos/" + pull.Repository
	repository, err := p.API.Call(ctx, "GET", repoRoute, nil)
	if err != nil {
		return nil, err
	}
	repo := value.Obj(repository)
	setting := "allow_merge_commit"
	if request["method"] == "squash" {
		setting = "allow_squash_merge"
	}
	if request["method"] == "rebase" {
		setting = "allow_rebase_merge"
	}
	if value.Obj(repo["permissions"])["push"] != true || repo[setting] != true {
		return nil, errors.New("current write permission and repository support for the selected merge method are required")
	}
	pullRoute := fmt.Sprintf("%s/pulls/%d", repoRoute, pull.Number)
	raw, err := p.API.Call(ctx, "GET", pullRoute, nil)
	if err != nil {
		return nil, err
	}
	if _, err = github.ObservePullMetadata(pull.Host+"/"+pull.Repository, pull.URL, raw); err != nil {
		return nil, err
	}
	m := value.Obj(raw)
	_, service := servicepolicy.Bound(ctx)
	var details value.Map
	if service || request["method"] == "rebase" {
		details, err = github.MergeStatus(ctx, p.API, pull)
		if err != nil {
			return nil, err
		}
	}
	queued := service && details["mergeQueue"] != nil
	if m["draft"] != false || value.Obj(m["head"])["sha"] != pull.Head || value.Obj(m["base"])["sha"] != pull.Base || m["mergeable"] != true || m["mergeable_state"] != "clean" && !(queued && m["mergeable_state"] == "blocked") {
		return nil, errors.New("GitHub has not reported a clean mergeable state on this PR head and base")
	}
	owner, repositoryName, _ := strings.Cut(pull.Repository, "/")
	raw, err = p.API.Call(ctx, "POST", "graphql", value.Map{"query": mergeStateQuery, "variables": value.Map{"owner": owner, "name": repositoryName, "number": pull.Number}})
	if err != nil {
		return nil, err
	}
	response := value.Obj(raw)
	status := value.Obj(value.Obj(value.Obj(response["data"])["repository"])["pullRequest"])
	decision, present := status["reviewDecision"]
	if status["state"] != "OPEN" || status["isDraft"] != false || status["mergeable"] != "MERGEABLE" || status["baseRefName"] != pull.BaseRef || response["errors"] != nil && !value.Equal(response["errors"], []any{}) || !strings.EqualFold(value.String(status["url"]), pull.URL) || status["headRefOid"] != pull.Head || status["baseRefOid"] != pull.BaseTip || status["mergeStateStatus"] != "CLEAN" && !(queued && status["mergeStateStatus"] == "BLOCKED") || !present || decision != nil && decision != "" && decision != "APPROVED" {
		return nil, errors.New("GitHub has not verified current review and merge prerequisites")
	}
	snapshot, err := github.RoundSnapshot(ctx, p.API, pull)
	if err != nil {
		return nil, fmt.Errorf("current merge checks unavailable: %w", err)
	}
	checks, workflows := value.List(snapshot["checks"]), value.List(snapshot["workflows"])
	if snapshot["result"] != "success" || len(checks) == 0 {
		return nil, errors.New("merge requires successful current checks on the exact published head and attempt")
	}
	passed := false
	for _, raw := range checks {
		passed = passed || value.Obj(raw)["bucket"] == "pass"
	}
	if !passed {
		return nil, errors.New("merge requires an observed passing current check")
	}
	for _, raw := range value.List(snapshot["required_checks"]) {
		required := value.Obj(raw)
		found := false
		for _, raw := range checks {
			check := value.Obj(raw)
			if check["bucket"] == "pass" && check["name"] == required["name"] && (value.Int(required["app_id"]) == 0 || value.Equal(check["app_id"], required["app_id"])) {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("required merge check %q lacks a successful current observation from the expected app", value.String(required["name"]))
		}
	}
	for _, raw := range workflows {
		run := value.Obj(raw)
		if run["status"] != "completed" || run["conclusion"] != "success" && run["conclusion"] != "skipped" && run["conclusion"] != "neutral" {
			return nil, errors.New("a current workflow attempt did not complete successfully")
		}
	}
	actor, err := p.actor(ctx)
	if err != nil {
		return nil, err
	}
	var extra value.Map
	if service {
		if details["reviewDecision"] != decision || details["mergeStateStatus"] != status["mergeStateStatus"] {
			return nil, errors.New("GitHub merge status changed")
		}
		extra, err = p.serviceMergeProof(ctx, pull, details, actor, request)
		if err != nil {
			return nil, err
		}
	}
	if request["method"] == "rebase" {
		_, tree, err := syntheticRevision(pull, details)
		if err != nil || value.Int(m["commits"]) < 1 || value.Int(m["commits"]) > 250 {
			return nil, errors.New("rebase lacks synthetic merge and bounded commit count")
		}
		if extra == nil {
			extra = value.Map{}
		}
		extra["tree"], extra["commits"] = tree, m["commits"]
	}
	fresh, err := p.currentPull(ctx, pull.URL)
	if err != nil {
		return nil, err
	}
	if err := (github.LifecyclePin{Pull: pull}).Check(github.LifecyclePin{Pull: fresh}, true, true, true); err != nil || pull.AuthorID <= 0 || fresh.AuthorID != pull.AuthorID || fresh.Title != pull.Title || fresh.Body != pull.Body {
		return nil, errors.Join(err, errors.New("PR changed while checking merge readiness"))
	}
	proof := value.Map{"actor_id": actor["id"], "author_id": pull.AuthorID, "review_decision": decision, "checks": mergeChecksDigest(checks, workflows, value.List(snapshot["required_checks"]))}
	if extra != nil {
		proof["service"] = extra
	}
	return proof, nil
}

func mergeChecksDigest(checks, workflows, required []any) string {
	parts := value.Map{}
	for key, rows := range map[string][]any{"checks": checks, "workflows": workflows, "required": required} {
		// GitHub pagination order is not part of the check evidence.
		digests := value.Map{}
		for _, row := range rows {
			digests[value.MustDigest(row)] = true
		}
		parts[key] = digests
	}
	return value.MustDigest(parts)
}

func (p GitHubPublisher) mergedEffect(ctx context.Context, request, expected value.Map) (value.Map, error) {
	root, n, err := endpoint(value.String(request["pr"]))
	if err != nil {
		return nil, err
	}
	raw, err := p.API.Call(ctx, "GET", root+"/pulls/"+n, nil)
	if err != nil {
		return nil, err
	}
	m := value.Obj(raw)
	base := value.Obj(m["base"])
	pin := value.Obj(value.Obj(expected["metadata"])["lifecycle"])
	proof := value.Obj(expected["merge"])
	commit := value.String(m["merge_commit_sha"])
	if proof["author_id"] != nil && !value.Equal(value.Obj(m["user"])["id"], proof["author_id"]) || !strings.EqualFold(value.String(m["html_url"]), value.String(request["pr"])) || m["merged"] != true || m["state"] != "closed" || !value.Text(m["merged_at"]) ||
		!value.Equal(value.Obj(m["merged_by"])["id"], proof["actor_id"]) || !positive(proof["actor_id"]) || value.Obj(m["head"])["sha"] != request["head"] ||
		base["ref"] != pin["base_ref"] || !strings.EqualFold("repos/"+value.String(value.Obj(base["repo"])["full_name"]), root) || !sha.MatchString(commit) {
		return nil, errors.New("original PR merge absent or attribution is incomplete; do not resend")
	}
	raw, err = p.API.Call(ctx, "GET", root+"/git/commits/"+commit, nil)
	if err != nil {
		return nil, err
	}
	object := value.Obj(raw)
	parents := value.List(object["parents"])
	target := value.String(pin["target"])
	wanted := []any{target}
	if request["method"] == "merge" {
		wanted = append(wanted, request["head"])
	}
	actual := make([]any, 0, len(parents))
	for _, parent := range parents {
		actual = append(actual, value.Obj(parent)["sha"])
	}
	if request["method"] == "rebase" && object["sha"] == commit {
		if err := p.verifyRebase(ctx, root, target, object, value.Obj(proof["service"])); err != nil {
			return nil, err
		}
	} else if object["sha"] != commit || !value.Equal(actual, wanted) {
		return nil, errors.New("merge commit parents do not match the reviewed target and method; do not resend")
	}
	raw, err = p.API.Call(ctx, "GET", root+"/git/ref/heads/"+url.PathEscape(value.String(pin["base_ref"])), nil)
	if err != nil {
		return nil, err
	}
	tip := value.String(value.Obj(value.Obj(raw)["object"])["sha"])
	if !sha.MatchString(tip) {
		return nil, errors.New("merged target ref unavailable")
	}
	if tip != commit {
		raw, err = p.API.Call(ctx, "GET", root+"/compare/"+commit+"..."+tip, nil)
		if err != nil {
			return nil, err
		}
		comparison := value.Obj(raw)
		if comparison["status"] != "ahead" || value.Obj(comparison["merge_base_commit"])["sha"] != commit {
			return nil, errors.New("authorized merge commit is not verified on the target branch")
		}
	}
	return value.Map{"pr": m["html_url"], "head": request["head"], "target": target, "commit": commit, "method": request["method"], "actor_id": proof["actor_id"], "merged_at": m["merged_at"]}, nil
}
