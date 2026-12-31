package tasks

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Historical checks cover only the assignment stored with the original
// result. They do not authorize a new claim or establish current coverage.
func (s *Store) originalCheck(entry value.Map) (taskChecks, error) {
	saved, err := s.Saved(entry)
	if err != nil {
		return taskChecks{}, err
	}
	if saved["cacheable"] != true || saved["go_external_review"] != nil {
		return taskChecks{}, errors.New("historical check requires a cacheable task with original evidence")
	}
	return s.taskChecks(entry, saved)
}

func historicalReply(entry, reply value.Map) value.Map {
	reply["expected"] = value.MustDigest(entry)
	reply["historical"] = true
	reply["current_coverage"] = false
	return reply
}

func (s *Store) OriginalChecks(keys []any) (value.Map, error) {
	if len(keys) == 0 {
		return nil, errors.New("original task keys required")
	}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	rows := []any{}
	seen := map[string]bool{}
	for _, raw := range keys {
		key := value.String(raw)
		if !value.Text(key) || seen[key] {
			return nil, errors.New("unique original task keys required")
		}
		seen[key] = true
		entry := value.Obj(value.Obj(m["entries"])[key])
		state, err := s.originalCheck(entry)
		if err != nil {
			return nil, err
		}
		reply := s.checkReply(entry, state, len(value.List(state.gate["rounds"]))-1)
		reply["fingerprint"] = state.primary["fingerprint"]
		reply["assignment"] = entry["components"]
		rows = append(rows, historicalReply(entry, reply))
	}
	return value.Map{"tasks": rows, "manifest": s.Manifest()}, nil
}

func (s *Store) SubmitOriginalCheck(ctx context.Context, key, expected, claim, round string, original []byte, report value.Map) (value.Map, error) {
	if !value.Text(key) || !value.Text(string(original)) || !workflowHash.MatchString(expected) {
		return nil, errors.New("original task key, expected state and response required")
	}
	var reply value.Map
	err := s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[key])
		if entry == nil || value.MustDigest(entry) != expected {
			return errors.New("original completion changed; inspect retained task again")
		}
		state, err := s.originalCheck(entry)
		if err != nil {
			return err
		}
		if state.primary["claim"] != claim {
			return errors.New("original checklist claim changed")
		}
		result, err := s.commitChecklist(entry, state, round, original, report)
		if err != nil {
			return err
		}
		reply = historicalReply(entry, result)
		return nil
	})
	return reply, err
}
