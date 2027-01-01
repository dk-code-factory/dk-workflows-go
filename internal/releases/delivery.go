package releases

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (c Controller) candidate(r Request) (value.Map, value.Map, error) {
	if !stable.MatchString(r.Version) || r.Pull < 1 {
		return nil, nil, errors.New("release version and pull number required")
	}
	ops, err := c.Journal.Operations(r.Repository)
	if err != nil {
		return nil, nil, err
	}
	for _, op := range ops {
		req, receipt := value.Obj(op["request"]), value.Obj(op["receipt"])
		if req["kind"] == "release-pr" && op["status"] == "verified" && value.Equal(value.Obj(req["approved"])["publication_authority"], c.authority("open", r.Version)) && value.Equal(receipt["pull"], r.Pull) {
			return value.Obj(req["expected"]), receipt, nil
		}
	}
	return nil, nil, errors.New("verified release PR receipt missing")
}
func (c Controller) releaseProof(ctx context.Context, r Request, pull github.Pull) (value.Map, error) {
	original, receipt, err := c.candidate(r)
	if err != nil {
		return nil, err
	}
	plan, err := c.plan(ctx, r)
	if err != nil || !value.Equal(original, plan) || pull.URL != receipt["url"] || pull.Head != receipt["head"] || pull.HeadRef != plan["branch"] || pull.BaseTip != plan["head"] || pull.BaseRef != "main" || pull.HeadRepository != pull.Repository || pull.Draft || !value.Equal(pull.AuthorID, plan["actor"]) {
		return nil, errors.Join(err, errors.New("release candidate changed"))
	}
	if err = c.verifyCommit(ctx, plan, pull.Head); err != nil {
		return nil, err
	}
	runs, err := github.Pages(ctx, c.API, c.root()+"/actions/workflows/release-pr.yml/runs?event=pull_request&head_sha="+pull.Head, "workflow_runs")
	if err != nil || len(runs) != 1 {
		return nil, errors.Join(err, errors.New("one release validation run required"))
	}
	run := value.Obj(runs[0])
	id, attempt := value.Int(run["id"]), value.Int(run["run_attempt"])
	if id < 1 || attempt < 1 || run["status"] != "completed" || run["conclusion"] != "success" || run["event"] != "pull_request" || run["head_sha"] != pull.Head || run["head_branch"] != pull.HeadRef || run["path"] != ".github/workflows/release-pr.yml" || !strings.EqualFold(value.String(value.Obj(run["head_repository"])["full_name"]), pull.Repository) {
		return nil, errors.New("release validation missing for current revision")
	}
	env, err := c.get(ctx, "environments/release")
	if err != nil || env["name"] != "release" || value.Int(env["id"]) <= 0 || len(value.List(env["protection_rules"])) == 0 {
		return nil, errors.Join(err, errors.New("protected release environment required"))
	}
	proof := value.Map{"plan": plan, "environment": value.MustDigest(env), "run": id, "attempt": attempt}
	if c.language() == "csharp" {
		proof["packages"], err = c.artifact(ctx, id, fmt.Sprintf("validated-packages-%d", attempt), attempt)
	}
	return proof, err
}
func (c Controller) delivery(ctx context.Context, r Request, plan value.Map) (value.Map, error) {
	if r.Action != "plan" && r.Action != "publish" {
		return nil, errors.New("expected plan or publish for release PR")
	}
	_, receipt, err := c.candidate(r)
	if err != nil {
		return nil, err
	}
	pr := value.String(receipt["url"])
	pin, err := github.ObserveLifecycle(ctx, c.API, r.Repository, pr)
	if err != nil {
		return nil, err
	}
	pull := pin.Pull
	pub := publication.GitHubPublisher{API: c.API, Directory: c.Directory,
		Authorize: func(ctx context.Context, kind string, a value.Map) error {
			if kind != "merge-pr" || a["pr"] != pr || a["method"] != r.Method || a["head"] != receipt["head"] || a["target"] != plan["head"] {
				return errors.New("release merge request changed")
			}
			p, e := c.Gate.Current()
			if e != nil {
				return e
			}
			if p.Releases != "explicit" && p.Releases != "automatic" {
				return errors.New("publication disabled")
			}
			return c.Gate.Merge("explicit", r.Method)
		},
		ReleaseProof: func(ctx context.Context, p github.Pull) (value.Map, error) { return c.releaseProof(ctx, r, p) },
	}
	expected, approved, err := pub.Prepare(ctx, value.Map{"kind": "merge-pr", "pr": pr, "authorize_merge": true, "method": r.Method, "head": pull.Head, "base": pull.Base, "target": pull.BaseTip})
	if err != nil {
		return nil, err
	}
	digest := value.MustDigest(value.Map{"approved": approved, "expected": expected})
	if r.Action == "plan" {
		return value.Map{"publication": expected, "method": r.Method, "publication_approval": digest}, nil
	}
	if !value.Text(r.Source) || len(r.Source) > 1024 || r.Approval != digest {
		return nil, errors.New("exact release merge approval required")
	}
	approved["source"], approved["approval"], approved["publication_authority"] = r.Source, digest, c.authority("merge", r.Version)
	op, err := c.Journal.Prepare(ctx, "merge-pr", pr, expected, approved)
	if err != nil {
		return nil, err
	}
	req := value.Obj(op["request"])
	if !value.Equal(req["expected"], expected) || !value.Equal(req["approved"], approved) {
		return nil, errors.New("existing release merge differs")
	}
	return c.Journal.Execute(ctx, value.String(op["operation"]), pub, op["status"] != "prepared")
}
func (c Controller) pullStatus(ctx context.Context, r Request) (value.Map, error) {
	_, receipt, err := c.candidate(r)
	if err != nil {
		return nil, err
	}
	m, err := c.get(ctx, fmt.Sprintf("pulls/%d", r.Pull))
	if err != nil || value.Obj(m["head"])["sha"] != receipt["head"] {
		return nil, errors.Join(err, errors.New("release head changed"))
	}
	if m["state"] == "closed" {
		merged, e := github.MergedRevision(ctx, c.API, r.Repository, r.Pull)
		if e != nil || merged == nil || merged["head"] != receipt["head"] || merged["base"] != "main" {
			return nil, errors.Join(e, errors.New("release merge unverified"))
		}
		result, err := c.status(ctx, r)
		if err != nil {
			return nil, err
		}
		result["merge"] = merged
		if run, e := c.landedRun(ctx, merged); e == nil {
			result["publish"] = value.Map{"state": run["status"], "conclusion": run["conclusion"], "attempt": run["run_attempt"], "receipt": value.Map{"run": run["id"], "head": merged["commit"]}}
		} else {
			result["publication_unconfirmed"] = true
		}
		return result, nil
	}
	pin, err := github.ObserveLifecycle(ctx, c.API, r.Repository, value.String(receipt["url"]))
	if err != nil {
		return nil, err
	}
	if pin.Pull.Head != receipt["head"] {
		return nil, errors.New("release head moved")
	}
	status, err := github.MergeStatus(ctx, c.API, pin.Pull)
	if err != nil {
		return nil, err
	}
	if status["mergeQueueEntry"] != nil {
		return (publication.GitHubPublisher{API: c.API}).QueueProgress(ctx, pin.Pull, status)
	}
	return value.Map{"head": pin.Pull.Head, "state": pin.Pull.State, "merged": false}, nil
}
