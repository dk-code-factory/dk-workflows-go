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
		rows, err := Pages(ctx, api, fmt.Sprintf("repos/%s/actions/runs/%d/attempts/%d/jobs", p.Repository, id, attempt), "jobs")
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
		for _, raw := range rows {
			job := value.Obj(raw)
			checkURL, parseErr := url.Parse(value.String(job["check_run_url"]))
			checkID := 0
			if parseErr == nil {
				checkID, _ = strconv.Atoi(checkURL.Path[strings.LastIndex(checkURL.Path, "/")+1:])
			}
			if checkID <= 0 || value.Int(job["id"]) <= 0 || job["run_id"] != nil && value.Int(job["run_id"]) != id || job["run_attempt"] != nil && value.Int(job["run_attempt"]) != attempt || !value.Text(job["name"]) || jobs[checkID] != nil {
				return nil, errors.New("ambiguous workflow job/attempt evidence")
			}
			jobs[checkID] = value.Map{"name": job["name"], "workflow": workflow, "run_id": id, "attempt": attempt, "job_id": job["id"], "status": job["status"], "conclusion": job["conclusion"]}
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
		for _, key := range []string{"workflow", "run_id", "attempt", "job_id"} {
			check[key] = job[key]
		}
		delete(jobs, value.Int(check["check_run_id"]))
	}
	// Every job in the latest attempts must appear in the exact-head check read.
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
	if pending {
		snapshot["result"], snapshot["raw_result"] = "pending", "pending"
	}
	return snapshot, nil
}
