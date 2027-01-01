package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func actionRequired(run value.Map) bool {
	return run["status"] == "action_required" || run["conclusion"] == "action_required"
}

// ForkRun verifies a run's immutable identity and its PR association. GitHub can
// omit pull_requests for fork gates. In that case only a unique open-PR
// association, with matching head repository and branch, supplies the binding.
func ForkRun(ctx context.Context, api API, p Pull, id, attempt int) (value.Map, error) {
	return forkRun(ctx, api, p, id, attempt, true)
}

// ForkExecution observes an original attempt without requiring the PR to remain
// open or at its old head. It grants no dispatch capability or current readiness.
func ForkExecution(ctx context.Context, api API, p Pull, id, attempt int) (value.Map, error) {
	return forkRun(ctx, api, p, id, attempt, false)
}

func forkRun(ctx context.Context, api API, p Pull, id, attempt int, association bool) (value.Map, error) {
	if id <= 0 || attempt <= 0 || p.HeadRepository == "" || strings.EqualFold(p.HeadRepository, p.Repository) {
		return nil, errors.New("fork run identity required")
	}
	root := fmt.Sprintf("repos/%s/actions/runs/%d", p.Repository, id)
	raw, err := api.Call(ctx, "GET", root, nil)
	if err != nil {
		return nil, err
	}
	run := value.Obj(raw)
	if !value.Equal(run["id"], id) || !value.Equal(run["run_attempt"], attempt) || run["event"] != "pull_request" || run["head_sha"] != p.Head || run["head_branch"] != p.HeadRef || !strings.EqualFold(value.String(value.Obj(run["repository"])["full_name"]), p.Repository) || !strings.EqualFold(value.String(value.Obj(run["head_repository"])["full_name"]), p.HeadRepository) {
		return nil, errors.New("fork run identity or attempt changed")
	}
	if association {
		prs, ok := run["pull_requests"].([]any)
		if !ok {
			return nil, errors.New("fork run PR associations unavailable")
		}
		if len(prs) == 0 {
			owner := strings.Split(p.HeadRepository, "/")[0]
			prs, err = Pages(ctx, api, fmt.Sprintf("repos/%s/pulls?state=open&head=%s", p.Repository, url.QueryEscape(owner+":"+p.HeadRef)), "")
			if err != nil {
				return nil, err
			}
			if len(prs) != 1 {
				return nil, errors.New("fork run requires one unambiguous head-to-PR association")
			}
			pr := value.Obj(prs[0])
			if !strings.EqualFold(value.String(pr["html_url"]), p.URL) || !strings.EqualFold(value.String(value.Obj(value.Obj(pr["head"])["repo"])["full_name"]), p.HeadRepository) || !strings.EqualFold(value.String(value.Obj(value.Obj(pr["base"])["repo"])["full_name"]), p.Repository) {
				return nil, errors.New("head-to-PR repository identity differs")
			}
		}
		if len(prs) != 1 {
			return nil, errors.New("ambiguous fork run PR association")
		}
		pr := value.Obj(prs[0])
		head, base := value.Obj(pr["head"]), value.Obj(pr["base"])
		if !value.Equal(pr["number"], p.Number) || p.Base == "" || base["sha"] != p.Base || head["sha"] != p.Head || head["ref"] != p.HeadRef || base["ref"] != p.BaseRef {
			return nil, errors.New("fork run PR association differs from reviewed source")
		}
		// The abbreviated run association has numeric repository IDs; full PR
		// associations have names as well. Neither can redirect the base or fork.
		forkID, baseID := value.Int(value.Obj(run["head_repository"])["id"]), value.Int(value.Obj(run["repository"])["id"])
		if forkID == baseID || p.HeadRepositoryID > 0 && p.HeadRepositoryID != forkID || p.BaseRepositoryID > 0 && p.BaseRepositoryID != baseID {
			return nil, errors.New("fork and target IDs changed")
		}
		for _, pair := range [][2]value.Map{{value.Obj(head["repo"]), value.Obj(run["head_repository"])}, {value.Obj(base["repo"]), value.Obj(run["repository"])}} {
			if !value.Equal(pair[0]["id"], value.Int(pair[0]["id"])) || value.Int(pair[0]["id"]) <= 0 || !value.Equal(pair[0]["id"], pair[1]["id"]) {
				return nil, errors.New("fork run association repository IDs differ")
			}
		}
	}
	jobs, err := Pages(ctx, api, fmt.Sprintf("%s/attempts/%d/jobs", root, attempt), "jobs")
	if err != nil {
		return nil, err
	}
	if association {
		deployments, err := api.Call(ctx, "GET", root+"/pending_deployments", nil)
		if err != nil {
			return nil, err
		}
		pending, ok := deployments.([]any)
		if !ok || len(pending) != 0 {
			return nil, errors.New("deployment gates cannot be approved as fork CI")
		}
	}
	return value.Map{"id": id, "attempt": attempt, "status": run["status"], "conclusion": run["conclusion"], "jobs": len(jobs), "repository_id": value.Obj(run["repository"])["id"], "head_repository_id": value.Obj(run["head_repository"])["id"]}, nil
}

// ForkGates scans the unfiltered listing so the filtered-search 1,000-run cap
// cannot hide gates. Every candidate is re-read with attempt-specific jobs.
func ForkGates(ctx context.Context, api API, p Pull) ([]value.Map, error) {
	if strings.EqualFold(p.HeadRepository, p.Repository) {
		return []value.Map{}, nil
	}
	runs, err := Pages(ctx, api, "repos/"+p.Repository+"/actions/runs", "workflow_runs")
	if err != nil {
		return nil, err
	}
	result := []value.Map{}
	seen := map[int]bool{}
	for _, raw := range runs {
		run := value.Obj(raw)
		id := value.Int(run["id"])
		if id <= 0 || !value.Equal(run["id"], id) || seen[id] {
			return nil, errors.New("missing or duplicate workflow run identity")
		}
		seen[id] = true
		if run["head_sha"] != p.Head || run["event"] != "pull_request" || !actionRequired(run) {
			continue
		}
		attempt := value.Int(run["run_attempt"])
		if attempt < 1 || !value.Equal(run["run_attempt"], attempt) {
			return nil, errors.New("invalid fork run attempt")
		}
		gate, err := ForkRun(ctx, api, p, id, attempt)
		if err != nil {
			return nil, err
		}
		if !actionRequired(gate) || value.Int(gate["jobs"]) != 0 {
			return nil, errors.New("fork gate changed or already has jobs")
		}
		result = append(result, gate)
	}
	return result, nil
}
