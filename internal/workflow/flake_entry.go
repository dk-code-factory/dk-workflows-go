package workflow

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (r *Runtime) flakeEvidence(ctx context.Context, request Request) (Outcome, error) {
	store, err := r.decisionStore()
	if err != nil {
		return Outcome{}, err
	}
	raw := value.Obj(request.Inputs["flakes"])
	mode := value.String(raw["mode"])
	if request.Inputs["flakes"] != nil && raw == nil || raw["mode"] != nil && mode == "" {
		return Outcome{}, errors.New("flake inputs require an object and a named mode")
	}
	if mode == "registry" {
		return r.registryAction(ctx, request, raw)
	}
	if mode == "" {
		mode = "status"
	}
	for key := range raw {
		if mode == "history" && (key == "workflow" || key == "job" || key == "test") {
			continue
		}
		if key != "mode" && (key != "issues" || mode != "discover" && mode != "sync") && (key != "offset" || mode != "status") {
			return Outcome{}, fmt.Errorf("unsupported flake input %q for %s", key, mode)
		}
	}
	if mode == "status" {
		return r.flakeStatus(request, store, raw)
	}
	return ci.Classify(ctx, time.Minute, nil, func(call context.Context) (Outcome, error) {
		reader := r.evidenceReader()
		switch mode {
		case "sync":
			return reader.syncFlakes(call, request, raw)
		case "history":
			return reader.flakeHistory(call, request, raw)
		case "inspect":
			return reader.inspectFlakeEvidence(call, request)
		case "discover":
			return reader.discoverFlakeEvidence(call, request, store, raw)
		default:
			return Outcome{}, errors.New("flake mode must be status, inspect, history, sync or discover")
		}
	})
}

func (r *Runtime) flakeStatus(request Request, store *decisions.Store, raw value.Map) (Outcome, error) {
	records, err := store.CurrentFlakes(r.PR)
	if err != nil {
		return Outcome{}, err
	}
	offset := value.Int(raw["offset"])
	if offset < 0 || offset > len(records) || raw["offset"] != nil && !value.Equal(raw["offset"], offset) {
		return Outcome{}, errors.New("invalid saved flake status offset")
	}
	rows := []any{}
	end := min(offset+20, len(records))
	for _, record := range records[offset:end] {
		e := record.Flake.Evidence
		rows = append(rows, value.Map{"id": record.ID, "revision": record.Revision, "issue": e.Issue,
			"test": record.Flake.Test, "signature": e.Signature, "workflow": e.Workflow, "job": e.Job, "freshness": record.Freshness})
	}
	report := value.Map{"flakes": rows, "total": len(records), "source": "saved evidence; live applicability has not been checked"}
	if end < len(records) {
		report["next_offset"] = end
	}
	return complete(request, report), nil
}

func (r *Runtime) inspectFlakeEvidence(ctx context.Context, request Request) (Outcome, error) {
	pin, err := r.ObserveBoundary(ctx, "ci", request)
	if err != nil {
		return Outcome{}, err
	}
	snapshot, err := github.RoundSnapshot(ctx, r.API, pin.Pull)
	if err != nil {
		return Outcome{}, err
	}
	c, err := newFlakeCollector(r.API, r.Repository, 8)
	if err != nil {
		return Outcome{}, err
	}
	jobs, err := flakeRoundJobs(snapshot)
	if err != nil {
		return Outcome{}, err
	}
	candidates := []any{}
	unresolved := []any{}
	for _, check := range jobs {
		job, err := loadFailedFlakeJob(ctx, c, check, pin.Pull)
		if err != nil {
			unresolved = append(unresolved, value.Map{"job": check["name"], "reason": err.Error()})
			continue
		}
		for _, step := range job.Steps {
			tests, _, err := c.namedTests(ctx, job, step, "")
			if err != nil {
				unresolved = append(unresolved, value.Map{"job": job.Job, "step": step.Number, "reason": err.Error()})
				continue
			}
			for _, test := range tests {
				if test.Outcome != "fail" {
					continue
				}
				if len(candidates) == 32 {
					return Outcome{}, errors.New("flake candidates exceed the bounded inspection limit")
				}
				candidates = append(candidates, value.Map{"test": test.Test, "signature": test.Signature, "workflow": job.Workflow, "job": job.Job,
					"failure": flakeRunRef{job.Run, job.Attempt, job.JobID}, "head": job.Head, "step": step.Number})
			}
		}
	}
	fresh, err := github.RoundSnapshot(ctx, r.API, pin.Pull)
	if err != nil || !sameFlakeRound(snapshot, fresh) {
		return Outcome{}, errors.Join(err, errors.New("CI changed while inspecting flake candidates"))
	}
	if err := r.CheckBoundary(ctx, "ci", pin, request); err != nil {
		return Outcome{}, err
	}
	report := value.Map{"head": pin.Pull.Head, "candidates": candidates, "unresolved": unresolved,
		"source": "current named failures; candidates do not establish flakiness or successful CI"}
	if len(unresolved) != 0 {
		return Outcome{ID: request.ID, Report: report}, errors.New("some current failure evidence was unavailable")
	}
	return complete(request, report), nil
}

func (r *Runtime) discoverFlakeEvidence(ctx context.Context, request Request, store *decisions.Store, raw value.Map) (Outcome, error) {
	settings, err := r.Engine.Config.Effective(ciFlakesSkill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if err != nil {
		return Outcome{}, err
	}
	limit := min(value.Int(settings.Options["max_issues"]), 1000)
	jobs := min(value.Int(settings.Options["max_runs"]), 200)
	window := time.Duration(min(value.Int(settings.Options["lookback_days"]), 3650)) * 24 * time.Hour
	c, err := newFlakeCollector(r.API, r.Repository, jobs)
	if err != nil {
		return Outcome{}, err
	}
	selectedPR := ""
	if r.PR != "" {
		identity, err := tasks.Identity(c.repository, r.PR)
		if err != nil {
			return Outcome{}, err
		}
		selectedPR = value.String(identity["pr"])
	}
	var numbers []int
	more := false
	if raw["issues"] != nil {
		rows, ok := raw["issues"].([]any)
		if !ok || len(rows) == 0 || len(rows) > limit {
			return Outcome{}, errors.New("supply a nonempty list of issue numbers within the configured bound")
		}
		for _, item := range rows {
			n := value.Int(item)
			if n <= 0 || !value.Equal(n, item) || slices.Contains(numbers, n) {
				return Outcome{}, errors.New("issue numbers must be distinct positive integers")
			}
			numbers = append(numbers, n)
		}
	} else {
		numbers, more, err = c.recentFlakeIssues(ctx, limit, window)
		if err != nil {
			return Outcome{}, err
		}
	}
	discovered, unresolved := []any{}, []any{}
	atLimit := func() bool { return len(discovered)+len(unresolved) >= 32 }
discovery:
	for _, n := range numbers {
		if err := ctx.Err(); err != nil {
			return Outcome{}, err
		}
		if atLimit() {
			break
		}
		issue := c.issue(ctx, n)
		if issue.err != nil {
			unresolved = append(unresolved, value.Map{"issue": n, "reason": issue.err.Error()})
			continue
		}
		if len(issue.declarations) == 0 && raw["issues"] != nil {
			unresolved = append(unresolved, value.Map{"issue": n, "reason": "no structured flake declaration"})
		}
		for _, d := range issue.declarations {
			if atLimit() {
				break discovery
			}
			proof, err := c.prove(ctx, n, d, issue.data)
			if err != nil {
				unresolved = append(unresolved, value.Map{"issue": n, "test": d.Test, "reason": err.Error()})
				continue
			}
			if err := ci.Phase(ctx, "save flake evidence"); err != nil {
				return Outcome{}, err
			}
			record, err := c.persist(ctx, store, selectedPR, d, proof, issue.data, window)
			switch {
			case errors.Is(err, errFlakeScopeCollision):
				unresolved = append(unresolved, value.Map{"issue": n, "test": d.Test, "reason": err.Error()})
			case err != nil:
				return Outcome{}, err
			default:
				discovered = append(discovered, value.Map{"issue": n, "test": d.Test, "knowledge": record.ID, "revision": record.Revision})
			}
		}
	}
	more = more || atLimit()
	return complete(request, value.Map{"flakes": discovered, "unresolved": unresolved, "limited": more, "checked_at": c.now.Format(time.RFC3339)}), nil
}

func (c *flakeCollector) recentFlakeIssues(ctx context.Context, limit int, since time.Duration) ([]int, bool, error) {
	var numbers []int
	perPage := min(limit, 100)
	scanned := 0
	for page := 1; scanned < limit; page++ {
		endpoint := fmt.Sprintf("repos/%s/issues?state=open&sort=updated&direction=desc&since=%s&per_page=%d&page=%d",
			c.repo, url.QueryEscape(c.now.Add(-since).Format(time.RFC3339)), perPage, page)
		raw, err := c.api.Call(ctx, "GET", endpoint, nil)
		if err != nil {
			return nil, false, err
		}
		rows, valid := raw.([]any)
		if !valid || len(rows) > perPage {
			return nil, false, errors.New("open issue inventory malformed")
		}
		for _, raw := range rows {
			if scanned >= limit {
				return numbers, true, nil
			}
			scanned++
			row := value.Obj(raw)
			if row["pull_request"] != nil || !strings.Contains(value.String(row["body"]), "```dk-flaky") {
				continue
			}
			n := value.Int(row["number"])
			if n <= 0 || slices.Contains(numbers, n) {
				return nil, false, errors.New("open flake issue inventory changed")
			}
			numbers = append(numbers, n)
		}
		if len(rows) < perPage {
			return numbers, false, nil
		}
	}
	return numbers, true, nil
}
