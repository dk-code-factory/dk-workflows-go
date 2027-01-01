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

// retainedAlternative selects a completed primary attempt only. Active
// claims and new analyses must still pass the normal capture checks.
func (s *Store) retainedAlternative(entry value.Map) (value.Map, bool, error) {
	managed := value.Obj(entry["managed"])
	if alternativeKind(managed) == "" || entry["claim"] != nil || entry["checklist"] == nil {
		return nil, false, nil
	}
	state, err := s.originalCheck(entry)
	if err != nil {
		return nil, true, err
	}
	components := value.Obj(entry["components"])
	if record := reassessmentRecord(components); (record != nil || managed["reassessment"] != nil) && !value.Equal(managed["reassessment"], record) {
		return nil, true, errors.New("changed reassessment binding")
	}
	if _, err := s.validateReassessment(entry, Capture{Key: value.String(entry["key"]), Components: components, Fingerprint: value.String(state.primary["fingerprint"])}); err != nil {
		return nil, true, err
	}
	reply := s.checkReply(entry, state, len(value.List(state.gate["rounds"]))-1)
	provenance := value.Obj(state.primary["provenance"])
	reply["assignment"] = value.Map{
		"task": components["task"], "options": components["options"],
		"git":                 value.Merge(value.Obj(provenance["commits"]), value.Map{"checkout": provenance["checkout"]}),
		"original_definition": managed["definition"], "original_result": reply["result"],
		"historical_completion_only": true,
		"instructions":               "Check only the retained evidence against the original checklist. Do not repeat analysis, edit or publish. This does not establish current coverage.",
	}
	reply["checklist"] = state.gate["contract"]
	reply["design_context"], reply["current_alignment_required"] = true, true
	if reply["action"] == "complete" {
		reply["action"] = "reuse"
	}
	return historicalReply(entry, reply), true, nil
}

func (s *Store) historicalPreparation(entries, request value.Map) (value.Map, bool, error) {
	items := value.List(request["tasks"])
	if len(items) == 0 {
		return nil, false, nil
	}
	rows := []any{}
	seen := map[string]bool{}
	for _, raw := range items {
		item := value.Obj(raw)
		key := value.String(item["key"])
		if len(item) != 1 || key == "" {
			return nil, false, nil
		}
		row, ok, err := s.retainedAlternative(value.Obj(entries[key]))
		if !ok || err != nil {
			return nil, ok, err
		}
		if seen[key] {
			return nil, true, errors.New("duplicate original task")
		}
		seen[key] = true
		rows = append(rows, row)
	}
	if len(value.Obj(request["recover"])) != 0 || request["retry"] == true || request["ci_repair"] == true || request["ci_rerun"] == true || request["reassessment"] != nil {
		return nil, true, errors.New("historical completion cannot spend recovery or retry allowances")
	}
	return value.Map{"tasks": rows, "manifest": s.Manifest()}, true, nil
}

// FinishHistorical checks the retained entry digest under the store lock
// before recording a follow-up. Other task kinds use live completion.
func (s *Store) FinishHistorical(ctx context.Context, key, claim, round string, original []byte, report value.Map) (value.Map, bool, error) {
	m, err := s.Read()
	if err != nil {
		return nil, false, err
	}
	row, ok, err := s.retainedAlternative(value.Obj(value.Obj(m["entries"])[key]))
	if !ok || err != nil {
		return nil, ok, err
	}
	result, err := s.SubmitOriginalCheck(ctx, key, value.String(row["expected"]), claim, round, original, report)
	if err != nil {
		return nil, true, err
	}
	if result["action"] == "recheck" {
		result["assignment"] = row["assignment"]
	}
	return result, true, nil
}
