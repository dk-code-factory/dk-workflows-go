package publication

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Called with both target locks held. A lower ceiling survives subsequent
// preparations. Pending and verified operations cannot be rewritten.
func reserveRetry(existing []value.Map, request value.Map) (value.Map, error) {
	approved := value.Obj(request["approved"])
	limit := value.Int(approved["automatic_limit"])
	if !value.Equal(limit, approved["automatic_limit"]) || limit < 0 || limit > 3 {
		return nil, errors.New("automatic retry limit must be 0..3")
	}
	reserved := 0
	var prior value.Map
	for _, row := range existing {
		req := value.Obj(row["request"])
		a := value.Obj(req["approved"])
		if req["kind"] != "ci-rerun" || row["status"] == "not_applied" || a["head"] != approved["head"] {
			continue
		}
		reserved++
		if raw := a["automatic_limit"]; raw != nil {
			limit = min(limit, value.Int(raw))
		}
		if value.Equal(a["run_id"], approved["run_id"]) && value.Equal(a["attempt"], approved["attempt"]) {
			if prior != nil || a["diagnosis"] == nil {
				return nil, errors.New("attempt belongs to an existing rerun controller")
			}
			prior = row
		}
	}
	if prior != nil {
		if prior["status"] != "prepared" {
			return prior, nil
		}
		if prior["intent"] != nil || prior["response"] != nil || prior["receipt"] != nil {
			return nil, errors.New("uncertain rerun operation")
		}
		approved["automatic_limit"] = limit
		path := value.String(prior["operation"])
		next := value.Clone(prior).(value.Map)
		delete(next, "operation")
		next["request"], next["request_hash"] = request, value.MustDigest(request)
		if !value.Equal(prior["request_hash"], next["request_hash"]) {
			if err := storage.Write(path, next); err != nil {
				return nil, err
			}
		}
		if reserved > limit {
			return nil, errors.New("automatic retry allowance exhausted")
		}
		next["operation"] = path
		return next, nil
	}
	if reserved >= limit {
		return nil, errors.New("automatic retry allowance exhausted")
	}
	return nil, nil
}

func retryReconcileArgs(target, path string, approved value.Map) []string {
	argv := []string{"dk-workflows", "ci", "retry", "reconcile", "--operation", path, "--pr", target, "--head", value.String(approved["head"])}
	if upstream := value.String(approved["upstream"]); upstream != "" {
		argv = append(argv, "--upstream", upstream)
	}
	return argv
}
