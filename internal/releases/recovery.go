package releases

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (c Controller) landedRun(ctx context.Context, merge value.Map) (value.Map, error) {
	file, event := "release.yml", "push"
	if c.language() == "cpp" {
		file, event = "release-publish.yml", "pull_request_target"
	}
	commit := value.String(merge["commit"])
	rows, err := github.Pages(ctx, c.API, c.root()+"/actions/workflows/"+file+"/runs?event="+event+"&head_sha="+commit, "workflow_runs")
	if err != nil || len(rows) != 1 {
		return nil, errors.Join(err, errors.New("expected one publication run on landed revision"))
	}
	run := value.Obj(rows[0])
	if run["path"] != ".github/workflows/"+file || run["event"] != event || run["head_sha"] != commit || run["head_branch"] != "main" || value.Int(run["id"]) < 1 || value.Int(run["run_attempt"]) < 1 || !strings.EqualFold(value.String(value.Obj(run["repository"])["full_name"]), strings.TrimPrefix(c.root(), "repos/")) {
		return nil, errors.New("publication run identity changed")
	}
	return run, nil
}

func (c Controller) recoveryPlan(ctx context.Context, r Request) (value.Map, error) {
	original, receipt, err := c.candidate(r)
	if err != nil {
		return nil, err
	}
	policy, err := c.Gate.Current()
	if err != nil {
		return nil, err
	}
	if policy.Releases != "explicit" && policy.Releases != "automatic" {
		return nil, errors.New("recovery needs publication authority")
	}
	merge, err := github.MergedRevision(ctx, c.API, r.Repository, r.Pull)
	if err != nil || merge == nil || merge["base"] != "main" || merge["head"] != receipt["head"] {
		return nil, errors.Join(err, errors.New("release merge unverified"))
	}
	run, err := c.landedRun(ctx, merge)
	if err != nil || run["status"] != "completed" || run["conclusion"] != "failure" {
		return nil, errors.Join(err, errors.New("requires a failed publication run"))
	}
	main, err := c.get(ctx, "git/ref/heads/main")
	if err != nil {
		return nil, err
	}
	head := value.String(value.Obj(main["object"])["sha"])
	if !sha.MatchString(head) {
		return nil, errors.New("invalid recovery target")
	}
	env, err := c.get(ctx, "environments/release")
	if err != nil || env["name"] != "release" || value.Int(env["id"]) < 1 || len(value.List(env["protection_rules"])) == 0 {
		return nil, errors.New("protected environment required")
	}
	actor, err := github.CurrentAccount(ctx, c.API)
	if err != nil {
		return nil, err
	}
	id, attempt := value.Int(run["id"]), value.Int(run["run_attempt"])
	file, job := "release.yml", "Sign and release"
	if c.language() == "cpp" {
		file, job = "release-publish.yml", "Publish signed tag and GitHub release"
	}
	inputs := value.Map{"pr": strconv.Itoa(r.Pull)}
	plan := value.Map{"head": head, "actor": actor, "policy": c.Gate.Digest(), "version": r.Version, "candidate": original, "merge": merge, "run": id, "attempt": attempt, "environment": value.MustDigest(env), "route": policy.Releases}
	rows, err := github.Pages(ctx, c.API, c.root()+fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs", id, attempt), "jobs")
	if err != nil {
		return nil, err
	}
	var publish value.Map
	for _, raw := range rows {
		m := value.Obj(raw)
		if m["name"] == job {
			if publish != nil {
				return nil, errors.New("ambiguous publication job")
			}
			publish = m
		}
	}
	if publish == nil || publish["status"] != "completed" {
		return nil, errors.New("missing terminal publication job")
	}
	tags, err := c.versions(ctx)
	if err != nil {
		return nil, err
	}
	var matches int
	for _, v := range tags {
		if v == r.Version {
			matches++
		}
	}
	if publish["conclusion"] == "skipped" && matches == 0 && attempt == 1 {
		// The release environment job never started on the original attempt.
	} else if c.language() == "csharp" && publish["conclusion"] == "failure" && matches == 1 {
		releases, err := github.Pages(ctx, c.API, c.root()+"/releases", "")
		if err != nil {
			return nil, err
		}
		for _, raw := range releases {
			if "v"+strings.TrimPrefix(value.String(value.Obj(raw)["tag_name"]), "v") == r.Version {
				return nil, errors.New("GitHub release already exists")
			}
		}
		plan["history"], err = c.artifact(ctx, id, fmt.Sprintf("nuget-package-%d", attempt), attempt)
		if err != nil {
			return nil, err
		}
		file = "recover-github-release.yml"
		inputs = value.Map{"release-run": strconv.Itoa(id), "release-attempt": strconv.Itoa(attempt)}
	} else {
		return nil, errors.New("manual reconciliation required, publication may have started")
	}
	if err = c.workflow(ctx, head, file, pullAdapters[c.language()].Workflows[file]); err != nil {
		return nil, err
	}
	plan["workflow"], plan["inputs"] = file, inputs
	return plan, nil
}
func (c Controller) recovery(ctx context.Context, r Request) (value.Map, error) {
	plan, err := c.recoveryPlan(ctx, r)
	if err != nil {
		return nil, err
	}
	digest := value.MustDigest(plan)
	if r.Action == "recovery-plan" {
		return value.Map{"recovery": plan, "recovery_approval": digest}, nil
	}
	if r.Approval != digest || !value.Text(r.Source) || len(r.Source) > 1024 {
		return nil, errors.New("separate exact recovery approval required")
	}
	return c.dispatch(ctx, r, plan, value.Map{"kind": kind, "route": plan["route"], "workflow": plan["workflow"], "version": r.Version, "source": r.Source, "approval": digest, "publication_authority": c.authority("recover", r.Version)})
}
