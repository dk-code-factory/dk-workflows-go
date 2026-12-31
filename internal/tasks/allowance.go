package tasks

import (
	"context"
	"errors"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Bound every source independently before intersecting limits. A later
// request can tighten a run but cannot restore a consumed allowance.
func processLimits(sources ...any) (value.Map, error) {
	maximum := value.Map{"review_cycles": 5, "retries_per_task": 1, "ci_repairs_per_cycle": 5, "ci_reruns_per_head": 3}
	limits := value.Clone(maximum).(value.Map)
	for _, source := range sources {
		if source == nil {
			continue
		}
		if _, ok := source.(value.Map); !ok {
			return nil, errors.New("invalid process limits")
		}
		for k, v := range value.Obj(source) {
			cap, known := maximum[k]
			min := 0
			if k == "review_cycles" {
				min = 1
			}
			n := value.Int(v)
			if !known || !value.Equal(v, n) || n < min || n > value.Int(cap) {
				return nil, errors.New("invalid process limits")
			}
			if n < value.Int(limits[k]) {
				limits[k] = n
			}
		}
	}
	return limits, nil
}

// ContinueRun records explicit user authorization supplied by the coordinator.
// It grants review cycles only. Task retries and CI counters are unchanged.
func (s *Store) ContinueRun(ctx context.Context, run string, request value.Map) (value.Map, error) {
	if !value.Text(run) || !value.Text(request["request_id"]) || !value.Text(request["authorization"]) || !value.Text(request["source"]) {
		return nil, errors.New("run, request_id, explicit user authorization and source required")
	}
	intent := value.Clone(request).(value.Map)
	if _, ok := intent["cycles"]; !ok {
		intent["cycles"] = 5
	}
	n := value.Int(intent["cycles"])
	if len(intent) != 4 || !value.Equal(intent["cycles"], n) || n < 1 || n > 5 {
		return nil, errors.New("continuation requires one to five additional review cycles")
	}
	var reply value.Map
	apply := func(target *Store, m value.Map) error {
		state := value.Obj(value.Obj(m["runs"])[run])
		if state == nil {
			return errors.New("unknown run for continuation")
		}
		budget, err := ReviewBudget(state)
		if err != nil {
			return err
		}
		grants := value.List(state["review_allowances"])
		for _, raw := range grants {
			old := value.Obj(raw)
			if old["request_id"] != intent["request_id"] {
				continue
			}
			for k, v := range intent {
				if !value.Equal(old[k], v) {
					return errors.New("continuation request already has different authorization")
				}
			}
			reply = value.Map{"action": "reuse", "allowance": old, "review_budget": budget, "manifest": target.Manifest()}
			return nil
		}
		limit := value.Int(budget["limit"])
		if value.Int(budget["used"]) != limit {
			return errors.New("continuation requires exhausted review allowance")
		}
		grant := value.Merge(intent, value.Map{"previous_limit": limit, "cycle_limit": limit + n, "authorized_at": float64(time.Now().UnixNano()) / 1e9})
		state["review_allowances"] = append(grants, grant)
		budget, err = ReviewBudget(state)
		if err != nil {
			return err
		}
		reply = value.Map{"action": "continued", "allowance": grant, "review_budget": budget, "manifest": target.Manifest()}
		return nil
	}
	err := s.transaction(ctx, func(m value.Map) error {
		owner, id, err := s.developmentBudgetOwner(m)
		if err != nil {
			return err
		}
		if owner == nil {
			return apply(s, m)
		}
		if run != id {
			return errors.New("continuation requires original development run")
		}
		origin, err := developmentOrigin(m)
		if err != nil {
			return err
		}
		return owner.transaction(ctx, func(original value.Map) error {
			if !value.Equal(value.Obj(original["go_development_budget_links"])[id], value.Map{"subject": s.Subject, "repository": origin["repository"]}) {
				return errors.New("original development budget provenance unavailable")
			}
			return apply(owner, original)
		})
	})
	return reply, err
}
