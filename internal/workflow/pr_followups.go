package workflow

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type followupJob struct {
	id       int
	required map[int]bool
	source   string
	file     string
}

func (f *followupJob) validate(rows []any, name string) error {
	matches := 0
	for _, raw := range rows {
		job := value.Obj(raw)
		if job["name"] != name {
			continue
		}
		matches++
		if !value.Equal(job["id"], f.id) || job["conclusion"] != "success" || job["status"] != "completed" {
			return errors.New("successful linked job identity changed")
		}
	}
	if matches != 1 {
		return errors.New("missing or ambiguous follow-up job")
	}
	return nil
}

func (f *followupJob) missing(observations []any) []int {
	found := map[int]bool{}
	for _, raw := range observations {
		proof := value.Obj(value.Obj(raw)["evidence"])
		if value.Equal(proof["job"], f.id) {
			found[value.Int(proof["step"])] = true
		}
	}
	var missing []int
	for number := range f.required {
		if !found[number] {
			missing = append(missing, number)
		}
	}
	slices.Sort(missing)
	return missing
}

func (r *Runtime) collectFollowup(ctx context.Context, c *flakeCollector, p github.Pull, check value.Map, prior previousFailures) (value.Map, []any, error) {
	run, id, ok := c.linkedJob(check)
	if !ok || check["conclusion"] != "success" {
		return nil, nil, nil
	}
	current, err := c.currentRun(ctx, p.Head, run)
	if err != nil {
		return nil, nil, err
	}
	workflow, name := value.String(current["path"]), value.String(check["name"])
	required := prior[[2]string{workflow, name}]
	if required == nil {
		return nil, nil, nil
	}
	attempt := value.Int(current["run_attempt"])
	if err := checkJobAttempt(check, run, attempt, id); err != nil {
		return nil, nil, err
	}
	root, err := r.Locations.Path("ci")
	if err != nil {
		return nil, nil, err
	}
	cache := filepath.Join(root, "history", value.MustDigest(c.repository), "attempts")
	if r.Directory != "" {
		if err := storage.OutsideCheckout(cache, r.Directory); err != nil {
			return nil, nil, err
		}
	}
	if resolved, err := storage.ResolveExisting(cache); err != nil || resolved != cache {
		return nil, nil, errors.New("private history cache path required")
	}
	job := &followupJob{id: id, required: required}
	scan := historyScan{collector: c, cache: cache, job: name, followup: job}
	history := github.HistoryRun{ID: run, Attempts: attempt, WorkflowID: value.Int(current["workflow_id"]), Workflow: workflow, Head: p.Head, Source: p.HeadRepository}
	if history.WorkflowID <= 0 {
		return nil, nil, errors.New("follow-up workflow unavailable")
	}
	if err := scan.collect(ctx, history, attempt); err != nil {
		return nil, nil, err
	}
	item := value.Map{"run_id": run, "attempt": attempt, "workflow": workflow, "job_id": id, "source_digest": job.source, "cached": scan.cached > 0}
	if job.file != "" {
		item["source_file"] = job.file
	}
	if err := c.verifyPRJob(ctx, p.Head, item); err != nil {
		return nil, nil, err
	}
	if missing := job.missing(scan.observations); len(missing) > 0 {
		item["missing_steps"] = missing
	}
	passes := []any{}
	for _, raw := range scan.observations {
		row := value.Obj(raw)
		if row["outcome"] == "pass" && required[value.Int(value.Obj(row["evidence"])["step"])] {
			passes = append(passes, row)
		}
	}
	return item, historyObservations(c.repository, passes), nil
}

func (r *Runtime) prFollowups(ctx context.Context, c *flakeCollector, registry ci.Registry, p github.Pull, snapshot value.Map) (value.Map, error) {
	data, err := registry.Load()
	if err != nil {
		return nil, err
	}
	prior := previousFailures{}
	for _, raw := range value.List(data["observations"]) {
		if err := ctx.Err(); err != nil {
			return nil, err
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
		return nil, nil
	}
	attempts, missing := []any{}, []any{}
	reads := 0
	for _, raw := range value.List(snapshot["checks"]) {
		check := value.Obj(raw)
		if check["bucket"] != "pass" {
			continue
		}
		reads++
		if reads > flakeMaxJobReads {
			missing = append(missing, "follow-up read limit reached")
			break
		}
		item, rows, err := r.collectFollowup(ctx, c, p, check, prior)
		if err != nil {
			missing = append(missing, value.Map{"check": check["name"], "reason": "follow-up identity or logs unavailable"})
			continue
		}
		if item == nil {
			continue
		}
		if err := registry.Save(ctx, rows); err != nil {
			return nil, err
		}
		attempts = append(attempts, item)
		if item["missing_steps"] != nil {
			missing = append(missing, value.Map{"job_id": item["job_id"], "steps": item["missing_steps"], "reason": "missing or incomplete successful test report"})
		}
	}
	if reads == 0 {
		return nil, nil
	}
	return value.Map{"attempts": attempts, "missing": missing}, nil
}

func (r *Runtime) optionalFollowups(ctx context.Context, c *flakeCollector, reg ci.Registry, p github.Pull, snapshot value.Map) value.Map {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil
	}
	report, err := ci.Classify(ctx, time.Until(deadline)/2, nil, func(call context.Context) (value.Map, error) { return r.prFollowups(call, c, reg, p, snapshot) })
	if err != nil {
		reason := "follow-up evidence unavailable"
		if errors.Is(err, context.DeadlineExceeded) {
			reason = "follow-up classification timed out"
		}
		return value.Map{"attempts": []any{}, "missing": []any{reason}}
	}
	return report
}
