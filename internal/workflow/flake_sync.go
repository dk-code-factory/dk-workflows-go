package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func historyObservations(repo string, rows []any) []any {
	observations := []any{}
	for _, raw := range rows {
		item := value.Obj(raw)
		proof := value.Obj(item["evidence"])
		row := value.Merge(item, value.Map{"repo": repo, "head": proof["head"], "run_id": proof["run"], "attempt": proof["attempt"], "job_id": proof["job"], "step": proof["step"], "completed_at": proof["completed_at"], "complete": true,
			"url": fmt.Sprintf("https://%s/actions/runs/%d/job/%d", repo, value.Int(proof["run"]), value.Int(proof["job"]))})
		delete(row, "evidence")
		row["log_digest"] = proof["log_digest"]
		observations = append(observations, row)
	}
	return observations
}

func (r *Runtime) syncFlakes(ctx context.Context, request Request, raw value.Map) (Outcome, error) {
	registry, err := ci.OpenRegistry(r.Locations, r.Directory, r.Repository)
	if err != nil {
		return Outcome{}, err
	}
	var numbers []int
	if v, ok := raw["issues"]; ok {
		rows := value.List(v)
		if len(rows) == 0 || len(rows) > 500 {
			return Outcome{}, errors.New("supply 1..500 issue numbers")
		}
		for _, row := range rows {
			n := value.Int(row)
			if n < 1 || !value.Equal(n, row) {
				return Outcome{}, errors.New("positive issue numbers required")
			}
			numbers = append(numbers, n)
		}
	}
	verified, err := registry.Synchronize(ctx, r.API, numbers, nil)
	if err != nil {
		return Outcome{}, err
	}
	entries := value.List(verified["entries"])
	preview := []any{}
	for _, raw := range entries[:min(len(entries), 20)] {
		entry := value.Obj(raw)
		preview = append(preview, value.Map{"workflow": entry["workflow"], "job": entry["job"], "test": entry["test"], "signature": entry["signature"], "issue_url": entry["issue_url"], "status": entry["status"]})
	}
	return complete(request, value.Map{"registry_file": registry.Path, "checked_at": verified["checked_at"], "entries": preview, "total": len(entries), "unavailable_issues": verified["unavailable_issues"], "authority": false}), nil
}
