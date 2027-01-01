package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type previousFailures map[[2]string]map[int]bool

func (c *flakeCollector) currentRun(ctx context.Context, head string, id int) (value.Map, error) {
	raw, err := c.api.Call(ctx, "GET", fmt.Sprintf("repos/%s/actions/runs/%d", c.repo, id), nil)
	run := value.Obj(raw)
	if err != nil || !value.Equal(run["id"], id) || run["status"] != "completed" || run["head_sha"] != head || value.Int(run["run_attempt"]) < 1 {
		return nil, errors.New("current workflow run changed or is incomplete")
	}
	return run, nil
}

func (c *flakeCollector) linkedJob(check value.Map) (int, int, bool) {
	link := value.String(check["link"])
	prefix := "https://" + c.repository + "/actions/runs/"
	var run, id int
	if _, err := fmt.Sscanf(strings.TrimPrefix(link, prefix), "%d/job/%d", &run, &id); err != nil || run <= 0 || id <= 0 || link != fmt.Sprintf("%s%d/job/%d", prefix, run, id) || check["app"] != "github-actions" || check["status"] != "completed" {
		return 0, 0, false
	}
	return run, id, true
}
func checkJobAttempt(check value.Map, run, attempt, id int) error {
	for key, want := range map[string]int{"run_id": run, "job_id": id, "attempt": attempt, "job_attempt": attempt} {
		if check[key] != nil && !value.Equal(check[key], want) {
			return errors.New("stale check attempt")
		}
	}
	return nil
}
func (c *flakeCollector) collectPRJob(ctx context.Context, p github.Pull, check value.Map) (value.Map, []any, error) {
	run, id, ok := c.linkedJob(check)
	if !ok {
		return nil, nil, nil
	}
	link := check["link"]
	current, err := c.currentRun(ctx, p.Head, run)
	if err != nil {
		return nil, nil, err
	}
	attempt := value.Int(current["run_attempt"])
	job, err := c.job(ctx, flakeRunRef{run, attempt, id})
	if err != nil {
		return nil, nil, err
	}
	if job.Head != p.Head || !strings.EqualFold(job.HeadRepository, p.HeadRepository) || job.Workflow != current["path"] || !value.Equal(current["workflow_id"], job.WorkflowID) || job.Job != check["name"] || job.Conclusion != check["conclusion"] || job.Conclusion != "failure" {
		return nil, nil, errors.New("current job identity differs from check")
	}
	if err := checkJobAttempt(check, run, attempt, id); err != nil {
		return nil, nil, err
	}
	steps, rows := []any{}, []any{}
	for _, step := range job.Steps {
		tests, digest, err := c.namedTests(ctx, job, step, "")
		if err != nil {
			return nil, nil, err
		}
		failed := []any{}
		for _, test := range tests {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			if test.Outcome != "fail" {
				continue
			}
			if len(rows) >= historyObservationLimit {
				return nil, nil, errors.New("PR test evidence limit reached")
			}
			item := value.Map{"test": test.Test, "outcome": test.Outcome, "signature": test.Signature}
			failed = append(failed, item)
			rows = append(rows, value.Merge(item, value.Map{"workflow": job.Workflow, "job": job.Job, "evidence": value.Clone(flakeRunProof(job, step, digest))}))
		}
		steps = append(steps, value.Map{"name": step.Name, "number": step.Number, "status": "completed", "conclusion": step.Conclusion, "report": value.Map{"complete": true, "tests": failed}})
	}
	item := value.Map{"link": link, "run_id": run, "attempt": attempt, "job_id": id, "workflow": job.Workflow, "job": job.Job, "check_name": check["name"], "check_workflow": check["workflow"], "status": "completed", "conclusion": job.Conclusion, "steps": steps}
	if err := c.verifyPRJob(ctx, p.Head, item); err != nil {
		return nil, nil, err
	}
	return item, historyObservations(c.repository, rows), nil
}

func (c *flakeCollector) verifyPRJob(ctx context.Context, head string, item value.Map) error {
	run, err := c.currentRun(ctx, head, value.Int(item["run_id"]))
	if err != nil || !value.Equal(run["run_attempt"], item["attempt"]) || run["path"] != item["workflow"] {
		return errors.New("workflow changed during PR classification")
	}
	return nil
}

func (r *Runtime) learnPRFlakes(ctx context.Context, request Request, pin github.LifecyclePin, snapshot value.Map) (value.Map, error) {
	if _, ok := r.API.(github.CIResourceAPI); !ok {
		return nil, nil
	}
	reg, err := ci.OpenRegistry(r.Locations, r.Directory, r.Repository)
	if err != nil {
		return nil, err
	}
	c, err := newFlakeCollector(r.API, r.Repository, flakeMaxJobReads)
	if err != nil {
		return nil, err
	}
	p := pin.Pull
	checks := []any{}
	attempted := 0
	for _, raw := range value.List(snapshot["checks"]) {
		check := value.Obj(raw)
		if check["bucket"] != "fail" {
			continue
		}
		attempted++
		if attempted > flakeMaxJobReads {
			return nil, errors.New("too many failed checks")
		}
		call, source := reg.TrackCheck(ctx, p.Head, check)
		item, rows, err := c.collectPRJob(call, p, check)
		if source != nil {
			if err != nil {
				source["error"] = err.Error()
			} else if item == nil {
				source["error"] = "missing linked Actions job"
			} else {
				for key, v := range item {
					source[key] = v
				}
				item = source
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil || item == nil {
			continue
		}
		if err := reg.Save(ctx, rows); err != nil {
			return nil, err
		}
		checks = append(checks, item)
	}
	learning := r.optionalFollowups(ctx, c, reg, p, snapshot)
	if snapshot["result"] == "success" && learning != nil {
		return value.Map{"learning": learning}, nil
	}
	if len(checks) == 0 {
		return nil, nil
	}
	settings, err := r.Engine.Config.Effective(ciFlakesSkill, r.Repository, r.Engine.Upstream, request.flakeOptions)
	if err != nil {
		return nil, err
	}
	evidence := value.Map{"repo": reg.Repository, "head": p.Head, "checks": checks}
	decision, err := reg.ClassifyPR(ctx, c.api, snapshot, evidence, settings.Options, nil, nil)
	if err != nil || decision == nil {
		return nil, err
	}
	for _, raw := range checks {
		if err := c.verifyPRJob(ctx, p.Head, value.Obj(raw)); err != nil {
			return nil, err
		}
	}
	read := github.CheckSnapshot
	if value.Equal(snapshot["round_version"], 1) {
		read = github.RoundSnapshot
	}
	fresh, err := read(ctx, c.api, p)
	if err != nil || !sameFlakeRound(snapshot, fresh) {
		return nil, errors.New("CI changed during PR discovery")
	}
	if err := r.CheckBoundary(ctx, "ci", pin, request); err != nil {
		return nil, err
	}
	if learning != nil {
		decision["learning"] = learning
	}
	decision["flake_checks"] = value.Map{"source": "registry", "verified_at": decision["verified_at"]}
	return decision, nil
}
