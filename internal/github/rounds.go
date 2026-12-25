package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// RoundSnapshot joins exact-head checks with the latest Actions attempts and
// their jobs. A completed old check cannot cover a queued or running rerun.
// Non-Actions checks and commit statuses retain their native check identities.
func RoundSnapshot(ctx context.Context, api API, p Pull) (value.Map, error) {
	snapshot, err := CheckSnapshot(ctx, api, p)
	if err != nil {
		return nil, err
	}
	for _, raw := range value.List(snapshot["checks"]) {
		check := value.Obj(raw)
		if check["check_run_id"] != nil && (!value.Text(check["app"]) || value.Int(check["app_id"]) <= 0) {
			return nil, errors.New("CI round check-run app provenance is unavailable")
		}
	}
	required, err := requiredChecks(ctx, api, p)
	if err != nil {
		return nil, err
	}
	snapshot["required_checks"] = required
	runs, err := Pages(ctx, api, fmt.Sprintf("repos/%s/actions/runs?head_sha=%s", p.Repository, url.QueryEscape(p.Head)), "workflow_runs")
	if err != nil {
		return nil, err
	}
	workflows := []any{}
	jobs := map[int]value.Map{}
	seenRuns := map[int]bool{}
	pending := false
	for _, raw := range runs {
		run := value.Obj(raw)
		id, attempt, workflow := value.Int(run["id"]), value.Int(run["run_attempt"]), value.Int(run["workflow_id"])
		if id <= 0 || attempt <= 0 || workflow <= 0 || seenRuns[id] || run["head_sha"] != p.Head {
			return nil, errors.New("ambiguous or stale workflow-run identity")
		}
		seenRuns[id] = true
		rows, err := Pages(ctx, api, fmt.Sprintf("repos/%s/actions/runs/%d/jobs?filter=all", p.Repository, id), "jobs")
		if err != nil {
			return nil, err
		}
		workflows = append(workflows, value.Map{"run_id": id, "attempt": attempt, "workflow_id": workflow, "status": run["status"], "conclusion": run["conclusion"]})
		pending = pending || run["status"] != "completed"
		if len(rows) == 0 {
			// A queued workflow may not have materialized jobs yet. Even a
			// completed workflow with unavailable jobs supplies no validation.
			pending = true
		}
		// A failed-job rerun inherits unaffected successful jobs. Select the
		// latest execution of each named job across this run's attempts, while
		// retaining the current aggregate attempt as the round identity.
		latest := map[string]value.Map{}
		currentAttempt := false
		for _, raw := range rows {
			job := value.Obj(raw)
			name, jobAttempt := value.String(job["name"]), value.Int(job["run_attempt"])
			if name == "" || value.Int(job["run_id"]) != id || jobAttempt <= 0 || jobAttempt > attempt || job["head_sha"] != p.Head {
				return nil, errors.New("stale or unavailable workflow job provenance")
			}
			currentAttempt = currentAttempt || jobAttempt == attempt
			previous := latest[name]
			if previous != nil && value.Int(previous["run_attempt"]) == jobAttempt {
				return nil, errors.New("ambiguous duplicate workflow job name/attempt")
			}
			if previous == nil || value.Int(previous["run_attempt"]) < jobAttempt {
				latest[name] = job
			}
		}
		pending = pending || !currentAttempt
		for _, job := range latest {
			checkURL, parseErr := url.Parse(value.String(job["check_run_url"]))
			checkID := 0
			if parseErr == nil {
				checkID, _ = strconv.Atoi(checkURL.Path[strings.LastIndex(checkURL.Path, "/")+1:])
			}
			if checkID <= 0 || value.Int(job["id"]) <= 0 || jobs[checkID] != nil {
				return nil, errors.New("ambiguous workflow job/attempt evidence")
			}
			jobs[checkID] = value.Map{"name": job["name"], "workflow": workflow, "run_id": id, "attempt": attempt, "job_attempt": job["run_attempt"], "job_id": job["id"], "status": job["status"], "conclusion": job["conclusion"]}
		}
	}
	checks := value.List(snapshot["checks"])
	for _, raw := range checks {
		check := value.Obj(raw)
		job := jobs[value.Int(check["check_run_id"])]
		if job == nil {
			if check["app"] == "github-actions" {
				// It belongs to an older attempt or its current job evidence
				// is unavailable. Neither case establishes round completion.
				pending = true
			}
			continue
		}
		if job["name"] != check["name"] || job["status"] != check["status"] || job["conclusion"] != check["conclusion"] {
			pending = true
		}
		for _, key := range []string{"workflow", "run_id", "attempt", "job_attempt", "job_id"} {
			check[key] = job[key]
		}
		delete(jobs, value.Int(check["check_run_id"]))
	}
	// Inherited jobs can be omitted from filter=latest check lists.
	// Read those exact check identities rather than treating old pending checks
	// or an arbitrary historical success as current validation.
	for id, job := range jobs {
		if value.Int(job["job_attempt"]) >= value.Int(job["attempt"]) {
			continue
		}
		raw, err := api.Call(ctx, "GET", fmt.Sprintf("repos/%s/check-runs/%d", p.Repository, id), nil)
		if err != nil {
			return nil, err
		}
		check := value.Obj(raw)
		if value.Int(check["id"]) != id || check["head_sha"] != p.Head || check["name"] != job["name"] || check["status"] != job["status"] || check["conclusion"] != job["conclusion"] || value.Obj(check["app"])["slug"] != "github-actions" || value.Int(value.Obj(check["app"])["id"]) <= 0 {
			return nil, errors.New("inherited job lacks matching exact-head check evidence")
		}
		bucket, err := checkRunBucket(check)
		if err != nil {
			return nil, err
		}
		checks = append(checks, value.Merge(job, value.Map{"check_run_id": id, "bucket": bucket, "app": "github-actions", "app_id": value.Obj(check["app"])["id"], "link": check["html_url"], "startedAt": check["started_at"]}))
		delete(jobs, id)
	}
	snapshot["checks"] = checks
	// Every selected current job needs matching exact-head check evidence.
	if len(jobs) > 0 {
		pending = true
	}
	snapshot["round_version"], snapshot["workflows"] = 1, workflows
	// Re-read the run inventory after jobs. Attempt movement and newly queued
	// workflows invalidate this finite snapshot rather than accepting old jobs.
	fresh, err := Pages(ctx, api, fmt.Sprintf("repos/%s/actions/runs?head_sha=%s", p.Repository, url.QueryEscape(p.Head)), "workflow_runs")
	if err != nil {
		return nil, err
	}
	if len(fresh) != len(workflows) {
		pending = true
	}
	for _, raw := range fresh {
		run := value.Obj(raw)
		matched := false
		for _, old := range workflows {
			previous := value.Obj(old)
			if value.Equal(previous["run_id"], run["id"]) && value.Equal(previous["attempt"], run["run_attempt"]) && value.Equal(previous["workflow_id"], run["workflow_id"]) && previous["status"] == run["status"] && previous["conclusion"] == run["conclusion"] && run["head_sha"] == p.Head {
				matched = true
			}
		}
		pending = pending || !matched
	}
	result := checkResult(checks)
	if pending {
		result = "pending"
	}
	snapshot["result"], snapshot["raw_result"] = result, result
	return snapshot, nil
}
