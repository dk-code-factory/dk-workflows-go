package tasks

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"sort"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func alternativeKind(managed value.Map) string {
	switch managed["kind"] {
	case "architecture", "alternatives":
		return "alternatives"
	case "assessed-alternatives":
		return "assessed-alternatives"
	}
	return ""
}

func alternativeOwner(managed value.Map) string {
	if owner := value.String(managed["skill"]); owner != "" {
		return owner
	}
	return "dk-workflows:dk-pr-review"
}

var alternativeRequests = []string{"alternatives_request", "alternatives_reassessment", "architecture_request"}

func matchesRequest(inputs, binding value.Map) bool {
	if binding == nil {
		return true
	}
	for _, name := range alternativeRequests {
		if value.Equal(inputs[name], binding) {
			return true
		}
	}
	return false
}

// A shared purpose assessment alone cannot displace a whole-problem chain.
// Include active claims so a restart never forks an unfinished comparison.
func alternativeRoute(entries value.Map, owner string, binding value.Map, includeAssessment bool) value.Map {
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var selected value.Map
	best := -1
	for _, key := range keys {
		entry := value.Obj(entries[key])
		managed := value.Obj(entry["managed"])
		kind := alternativeKind(managed)
		if kind == "" || !matchesRequest(value.Obj(value.Obj(entry["components"])["inputs"]), binding) {
			continue
		}
		rank := 0
		if managed["stage"] == "assessment" {
			if !includeAssessment {
				continue
			}
			if kind == "alternatives" {
				rank = 2
			}
		} else {
			rank = 4
			if kind == "assessed-alternatives" {
				rank = 6
			}
		}
		candidate := alternativeOwner(managed)
		if candidate == owner {
			rank++
		}
		if rank > best {
			selected = value.Map{"owner": candidate, "kind": kind}
			best = rank
		}
	}
	return selected
}

// AlternativeHistory reads the original capture and its own checklist. Never
// regenerate the contract with today's skill or infer coverage of today's diff.
func (s *Store) AlternativeHistory(key, owner string) (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	entries := value.Obj(m["entries"])
	if key == "" {
		return value.Map{"route": alternativeRoute(entries, owner, nil, true)}, nil
	}
	return s.historicalAlternative(value.Obj(entries[key]))
}

func (s *Store) historicalAlternative(entry value.Map) (value.Map, error) {
	managed := value.Obj(entry["managed"])
	definition := value.Obj(managed["definition"])
	if alternativeKind(managed) == "" || value.Obj(definition["git"]) == nil || !value.Text(managed["stage"]) {
		return nil, errors.New("missing original alternatives definition")
	}
	for _, field := range []string{"inputs", "resources", "instructions"} {
		if raw, ok := definition[field]; ok && value.Obj(raw) == nil {
			return nil, errors.New("damaged original alternatives paths")
		}
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return nil, err
	}
	original := value.Clone(entry).(value.Map)
	delete(original, "managed")
	var accepted bool
	if entry["go_completion"] != nil {
		checks, err := s.completion(original)
		if err != nil {
			return nil, err
		}
		accepted = entry["checklist"] == nil && entry["claim"] == nil && entry["invalidated"] == nil && saved["status"] == "complete" && checks["outcome"] == "complete" && value.Equal(checks["contract"], CompletionChecklist())
	} else {
		checks, err := s.taskChecks(original, saved)
		if err != nil {
			return nil, err
		}
		accepted = checks.gate["outcome"] == "complete"
	}
	if !accepted || saved["cacheable"] != true {
		return nil, errors.New("historical alternatives require a complete capture and checklist")
	}
	components := value.Obj(entry["components"])
	if record := reassessmentRecord(components); record != nil || managed["reassessment"] != nil {
		if record == nil || !value.Equal(record, managed["reassessment"]) {
			return nil, errors.New("missing or changed managed reassessment binding")
		}
		if _, err := s.validateReassessment(entry, Capture{Key: value.String(entry["key"]), Components: components, Fingerprint: value.String(saved["fingerprint"])}); err != nil {
			return nil, err
		}
	}
	options := value.Obj(components["options"])
	assigned := value.Obj(options["alternatives"])
	if assigned == nil {
		assigned = value.Obj(options["architecture"])
	}
	if alternativeKind(managed) == "assessed-alternatives" {
		assigned = value.Obj(options["assessed_alternatives"])
	}
	if assigned["stage"] != managed["stage"] || !value.Equal(assigned["decision"], managed["decision"]) {
		return nil, errors.New("alternatives stage differs from original capture")
	}
	if Key(s.Subject, value.String(value.Obj(components["task"])["id"]), value.String(value.Obj(components["skill"])["identity"]), value.Obj(components["options"])) != entry["key"] {
		return nil, errors.New("alternatives key differs from original capture")
	}
	var handle any
	if required, err := NativeRequired(components); err != nil {
		return nil, err
	} else if required {
		raw, err := base64.StdEncoding.Strict().DecodeString(value.String(value.Obj(saved["native_execution"])["evidence"]))
		if err != nil {
			return nil, err
		}
		receipt, err := value.Object(raw)
		if err != nil {
			return nil, err
		}
		if entry["go_completion"] != nil && (!value.Equal(receipt["sdk_result"], 1) || value.Obj(value.Obj(receipt["invocation"])["native_result"]) == nil) {
			return nil, errors.New("assessed SDK history requires original terminal native evidence")
		}
		handle = value.Obj(receipt["invocation"])["handle"]
		if !value.Text(handle) {
			return nil, errors.New("missing original native handle")
		}
	}
	return value.Map{"key": entry["key"], "report": saved["normalized"], "native_handle": handle,
		"commits": value.Obj(saved["provenance"])["commits"], "fingerprint": saved["fingerprint"],
		"reference":      filepath.Join(s.Root, "results", value.String(value.Obj(entry["result"])["file"])),
		"initial_review": true, "design_context": true, "current_alignment_required": true}, nil
}
