package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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

func (c *flakeCollector) collectPRJob(ctx context.Context, p github.Pull, check value.Map, prior previousFailures) (value.Map, []any, error) {
	link := value.String(check["link"])
	prefix := "https://" + c.repository + "/actions/runs/"
	var run, id int
	if _, err := fmt.Sscanf(strings.TrimPrefix(link, prefix), "%d/job/%d", &run, &id); err != nil || run <= 0 || id <= 0 || link != fmt.Sprintf("%s%d/job/%d", prefix, run, id) || check["app"] != "github-actions" || check["status"] != "completed" {
		return nil, nil, nil
	}
	current, err := c.currentRun(ctx, p.Head, run)
	if err != nil {
		return nil, nil, err
	}
	scope := prior[[2]string{value.String(current["path"]), value.String(check["name"])}]
	if prior != nil && scope == nil {
		return nil, nil, nil
	}
	attempt := value.Int(current["run_attempt"])
	job, err := c.job(ctx, flakeRunRef{run, attempt, id})
	if err != nil {
		return nil, nil, err
	}
	if job.Head != p.Head || !strings.EqualFold(job.HeadRepository, p.HeadRepository) || job.Workflow != current["path"] || !value.Equal(current["workflow_id"], job.WorkflowID) || job.Job != check["name"] || job.Conclusion != check["conclusion"] || (prior == nil && job.Conclusion != "failure") || (prior != nil && job.Conclusion != "success") {
		return nil, nil, errors.New("current job identity differs from check")
	}
	for key, want := range map[string]int{"run_id": run, "job_id": id, "attempt": attempt, "job_attempt": attempt} {
		if check[key] != nil && !value.Equal(check[key], want) {
			return nil, nil, errors.New("stale check attempt")
		}
	}
	steps, rows := []any{}, []any{}
	for _, step := range job.Steps {
		if prior != nil && !scope[step.Number] {
			continue
		}
		tests, digest, err := c.namedTests(ctx, job, step, "")
		if err != nil {
			return nil, nil, err
		}
		failed := []any{}
		for _, test := range tests {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			if prior == nil && test.Outcome != "fail" || prior != nil && test.Outcome != "pass" {
				continue
			}
			if len(rows) >= historyObservationLimit {
				return nil, nil, errors.New("PR test evidence limit reached")
			}
			item := value.Map{"test": test.Test, "outcome": test.Outcome, "signature": test.Signature}
			if prior == nil {
				failed = append(failed, item)
			}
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

func (c *flakeCollector) followups(ctx context.Context, registry ci.Registry, p github.Pull, snapshot value.Map) (int, error) {
	data, err := registry.Load()
	if err != nil {
		return 0, err
	}
	prior := previousFailures{}
	for _, raw := range value.List(data["observations"]) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		row := value.Obj(raw)
		if row["head"] != p.Head || row["outcome"] != "fail" || row["complete"] != true {
			continue
		}
		key := [2]string{value.String(row["workflow"]), value.String(row["job"])}
		if prior[key] == nil {
			prior[key] = map[int]bool{}
		}
		prior[key][value.Int(row["step"])] = true
	}
	if len(prior) == 0 {
		return 0, nil
	}
	count, reads := 0, 0
	for _, raw := range value.List(snapshot["checks"]) {
		check := value.Obj(raw)
		if check["bucket"] != "pass" {
			continue
		}
		reads++
		if reads > flakeMaxJobReads {
			break
		}
		_, rows, err := c.collectPRJob(ctx, p, check, prior)
		if err != nil {
			continue
		}
		if err := registry.Save(ctx, rows); err != nil {
			return count, err
		}
		count += len(rows)
	}
	return count, nil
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
	for _, raw := range value.List(snapshot["checks"]) {
		check := value.Obj(raw)
		if check["bucket"] != "fail" {
			continue
		}
		if len(checks) >= flakeMaxJobReads {
			return nil, errors.New("too many failed checks")
		}
		item, rows, err := c.collectPRJob(ctx, p, check, nil)
		if err != nil || item == nil {
			continue
		}
		if err := reg.Save(ctx, rows); err != nil {
			return nil, err
		}
		checks = append(checks, item)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_, _ = ci.Classify(ctx, time.Until(deadline)/2, nil, func(call context.Context) (int, error) { return c.followups(call, reg, p, snapshot) })
	}
	if len(checks) == 0 {
		return nil, nil
	}
	settings, err := r.Engine.Config.Effective(ciFlakesSkill, r.Repository, r.Engine.Upstream, request.flakeOptions)
	if err != nil {
		return nil, err
	}
	evidence := value.Map{"repo": reg.Repository, "head": p.Head, "checks": checks}
	decision, err := reg.ClassifyPR(ctx, c.api, snapshot, evidence, settings.Options)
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
	decision["flake_checks"] = value.Map{"source": "registry", "verified_at": decision["verified_at"]}
	return decision, nil
}
