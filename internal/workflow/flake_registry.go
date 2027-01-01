package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// RegistryReport never publishes or requests a CI action.
func (r *Runtime) RegistryReport(ctx context.Context, action string, opts value.Map, targets []value.Map, history bool) (value.Map, error) {
	registry, err := ci.OpenRegistry(r.Locations, r.Directory, r.Repository)
	if err != nil {
		return nil, err
	}
	if action == "status" {
		return registry.Report(nil, nil, false)
	}
	if action == "show" && len(targets) != 1 {
		return nil, errors.New("show requires one exact test target")
	}
	if targets != nil && (len(targets) == 0 || len(targets) > 500) {
		return nil, errors.New("supply 1..500 exact targets")
	}
	for _, target := range targets {
		for _, key := range []string{"workflow", "job", "test", "signature"} {
			if !value.Text(target[key]) {
				return nil, errors.New("exact workflow, job, test and signature required")
			}
		}
	}
	return ci.Classify(ctx, time.Minute, nil, func(call context.Context) (value.Map, error) {
		reader := r.evidenceReader()
		switch action {
		case "discover":
			return reader.discoverRegistry(call, registry, opts, targets)
		case "list", "sync", "show":
			var target value.Map
			if action == "show" {
				target = targets[0]
			} else if targets != nil {
				return nil, errors.New("unexpected targets")
			}
			verified, err := registry.Synchronize(call, reader.API, nil, targets)
			if err != nil {
				return nil, err
			}
			return registry.Report(verified, target, history)
		default:
			return nil, errors.New("expected status, list, sync, show or discover")
		}
	})
}

func (r *Runtime) discoverRegistry(ctx context.Context, reg ci.Registry, opts value.Map, targets []value.Map) (value.Map, error) {
	settings, err := r.Engine.Config.Effective(ciFlakesSkill, r.Repository, r.Engine.Upstream, opts)
	if err != nil {
		return nil, err
	}
	days, runs, limit := value.Int(settings.Options["lookback_days"]), value.Int(settings.Options["max_runs"]), value.Int(settings.Options["max_issues"])
	if days < 1 || days > 365 || runs < 1 || runs > 100 || limit < 1 || limit > 500 {
		return nil, errors.New("discovery supports 1..365 days, 1..100 runs, 1..500 issues")
	}
	c, err := newFlakeCollector(r.API, r.Repository, historyJobLimit)
	if err != nil {
		return nil, err
	}
	report := value.Map{"limits": value.Merge(github.FlakeReadLimits(), value.Map{"days": days, "runs": runs, "open_issues": limit}), "targets": targets, "runs": 0, "attempts": 0, "cached_attempts": 0, "scanned_at": c.now.Format(time.RFC3339Nano)}
	issues, limited, err := c.openFlakeIssues(ctx, limit)
	missing, limits, files := []any{}, []any{}, []any{}
	if err != nil {
		missing = append(missing, "open issue inventory unavailable")
	}
	if limited {
		limits = append(limits, "open_issues")
	}
	report["open_issues"] = len(issues)
	issuesPath, saveErr := reg.SaveEvidence(value.Map{"open_issues": issues, "complete": err == nil && !limited})
	if saveErr != nil {
		return nil, saveErr
	}
	report["issues_file"] = issuesPath
	workflows := map[string]map[string]bool{}
	if targets == nil {
		workflows[""] = nil
	}
	if targets != nil {
		numbers, err := reg.CandidateIssues(ctx, issues, targets)
		if err != nil {
			return nil, err
		}
		verified, err := reg.Synchronize(ctx, r.API, numbers, targets)
		if err != nil {
			return nil, err
		}
		for _, target := range targets {
			active := slices.ContainsFunc(value.List(verified["entries"]), func(raw any) bool {
				entry := value.Obj(raw)
				return entry["active"] == true && entry["workflow"] == target["workflow"] && entry["job"] == target["job"] && entry["test"] == target["test"] && entry["signature"] == target["signature"]
			})
			if !active {
				name := value.String(target["workflow"])
				if workflows[name] == nil {
					workflows[name] = map[string]bool{}
				}
				workflows[name][value.String(target["job"])] = true
			}
		}
	}
	for _, workflow := range slices.Sorted(maps.Keys(workflows)) {
		remaining := runs - value.Int(report["runs"])
		if remaining <= 0 {
			if !slices.Contains(limits, "runs") {
				limits = append(limits, "runs")
			}
			break
		}
		filters := value.Map{"mode": "history"}
		if workflow != "" {
			filters["workflow"] = workflow
		}
		request := Request{Invocation: config.Invocation{Skill: ciFlakesSkill, Options: value.Merge(opts, value.Map{"max_runs": remaining})}}
		out, err := r.scanHistory(ctx, request, filters, workflows[workflow])
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, github.ErrAccessDenied) {
				return nil, err
			}
			missing = append(missing, "workflow history unavailable: "+workflow)
			continue
		}
		files = append(files, out.Report["evidence_file"])
		if out.Report["limited"] == true && !slices.Contains(limits, "runs") {
			limits = append(limits, "runs")
		}
		for _, k := range []string{"runs", "attempts", "cached_attempts"} {
			report[k] = value.Int(report[k]) + value.Int(out.Report[k])
		}
		missing = append(missing, value.List(out.Report["missing"])...)
	}
	numbers, err := reg.CandidateIssues(ctx, issues, targets)
	if err != nil {
		return nil, err
	}
	verified, err := reg.Synchronize(ctx, r.API, numbers, targets)
	if err != nil {
		return nil, err
	}
	report["verification"], report["missing"], report["limits_reached"], report["evidence_files"] = verified, missing, limits, files
	file, err := reg.SaveEvidence(report)
	if err != nil {
		return nil, err
	}
	report["evidence_file"] = file
	return reg.Report(report, nil, false)
}

func (c *flakeCollector) openFlakeIssues(ctx context.Context, limit int) ([]value.Map, bool, error) {
	issues := []value.Map{}
	seen := map[int]bool{}
	per := min(100, limit)
	for page := 1; page <= 20; page++ {
		endpoint := fmt.Sprintf("repos/%s/issues?state=open&sort=updated&direction=desc&per_page=%d&page=%d", c.repo, per, page)
		raw, err := c.api.Call(ctx, "GET", endpoint, nil)
		if err != nil {
			return issues, false, err
		}
		rows := value.List(raw)
		if rows == nil || len(rows) > per {
			return issues, false, errors.New("invalid issue inventory")
		}
		for _, raw := range rows {
			row := value.Obj(raw)
			if row["pull_request"] != nil {
				continue
			}
			n := value.Int(row["number"])
			if n < 1 || !value.Equal(row["number"], n) || seen[n] {
				return issues, false, errors.New("ambiguous issue inventory")
			}
			seen[n] = true
			issues = append(issues, row)
			if len(issues) == limit {
				return issues, true, nil
			}
		}
		if len(rows) < per {
			return issues, false, nil
		}
	}
	return issues, true, nil
}

// registryAction shares the explicit CLI reader. Only a requested discovery
// may enumerate Actions history. Declaration admission remains separate.
func (r *Runtime) registryAction(ctx context.Context, request Request, raw value.Map) (Outcome, error) {
	action := value.String(raw["action"])
	compact, history := true, false
	offset, limit := 0, 20
	var targets []value.Map
	for key, v := range raw {
		switch key {
		case "mode", "action":
		case "compact", "history":
			flag, ok := v.(bool)
			if !ok {
				return Outcome{}, errors.New("compact and history must be boolean")
			}
			if key == "compact" {
				compact = flag
			} else {
				history = flag
			}
		case "offset", "limit":
			n := value.Int(v)
			if !value.Equal(n, v) || n < 0 {
				return Outcome{}, errors.New("nonnegative integer paging parameters required")
			}
			if key == "offset" {
				offset = n
			} else {
				limit = n
			}
		case "targets":
			if action != "show" && action != "discover" || len(value.List(v)) == 0 {
				return Outcome{}, errors.New("only show and discover accept nonempty targets")
			}
			for _, item := range value.List(v) {
				targets = append(targets, value.Obj(item))
			}
		default:
			return Outcome{}, fmt.Errorf("unsupported flake registry input %q", key)
		}
	}
	if limit < 1 || limit > 100 || !compact && (raw["offset"] != nil || raw["limit"] != nil) {
		return Outcome{}, errors.New("paging requires compact output and limit 1..100")
	}
	if history && (compact || action != "list" && action != "show") {
		return Outcome{}, errors.New("history requires full list or show output")
	}
	if r.PR != "" {
		if _, err := github.PRRepository(r.Repository, r.PR); err != nil {
			return Outcome{}, err
		}
	}
	report, err := r.RegistryReport(ctx, action, request.Invocation.Options, targets, history)
	if err != nil {
		return Outcome{}, err
	}
	if compact {
		report, err = ci.CompactFlakes(report, offset, limit)
		if err != nil {
			return Outcome{}, err
		}
	}
	return complete(request, value.Map{"registry": report, "authority": false}), nil
}
