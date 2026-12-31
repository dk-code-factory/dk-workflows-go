package tasks

import (
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func taskPointer(parts []string) string {
	var b strings.Builder
	for _, part := range parts {
		b.WriteByte('/')
		b.WriteString(strings.ReplaceAll(strings.ReplaceAll(part, "~", "~0"), "/", "~1"))
	}
	return b.String()
}

func taskChanges(before, after value.Map) []any {
	changes := []any{}
	var compare func([]string, value.Map, value.Map)
	compare = func(path []string, old, next value.Map) {
		names := make([]string, 0, len(old)+len(next))
		for key := range old {
			names = append(names, key)
		}
		for key := range next {
			if _, ok := old[key]; !ok {
				names = append(names, key)
			}
		}
		sort.Strings(names)
		for _, key := range names {
			prior, had := old[key]
			current, has := next[key]
			parts := append(path, key)
			if had && has {
				if a, b := value.Obj(prior), value.Obj(current); a != nil && b != nil {
					compare(parts, a, b)
					continue
				}
				if value.Equal(prior, current) {
					continue
				}
			}
			row := value.Map{"path": taskPointer(parts), "change": "changed"}
			if had {
				row["old"] = taskChangeIdentity(parts, prior)
			} else {
				row["change"] = "added"
			}
			if has {
				row["new"] = taskChangeIdentity(parts, current)
			} else {
				row["change"] = "removed"
			}
			changes = append(changes, row)
		}
	}
	compare(nil, before, after)
	return changes
}

func taskChangeIdentity(parts []string, item any) value.Map {
	if (parts[0] == "skill" || parts[0] == "instructions" || parts[0] == "inputs") && parts[len(parts)-1] == "sha256" && workflowHash.MatchString(value.String(item)) {
		return value.Map{"hash": item}
	}
	return value.Map{"sha256": value.MustDigest(item)}
}

// InspectTask includes only content identities in the optional change list.
func (s *Store) InspectTask(c Capture, entry value.Map, explain bool) value.Map {
	row := s.Describe(c, entry)
	if !explain {
		return row
	}
	previous := value.Obj(entry["components"])
	changed := taskChanges(previous, c.Components)
	blockers := []any{}
	explanation := value.Map{"changes": changed, "current_fingerprint": c.Fingerprint, "previous_capture": nil, "previous_capture_fingerprint": nil, "result_fingerprint": nil}
	if !c.Cacheable {
		blockers = append(blockers, "noncacheable_task")
	}
	if entry["claim"] != nil {
		blockers = append(blockers, "unfinished_claim")
	}
	if entry["invalidated"] != nil {
		blockers = append(blockers, "explicit_invalidation")
	}
	if previous == nil {
		blockers = append(blockers, "no_previous_capture")
	} else {
		explanation["previous_capture"] = value.Map{"manifest": s.Manifest(), "pointer": taskPointer([]string{"entries", c.Key, "components"})}
		explanation["previous_capture_fingerprint"] = value.MustDigest(previous)
		if len(changed) > 0 {
			blockers = append(blockers, "changed_inputs")
		}
	}
	if diagnostic := value.Obj(row["execution_diagnostic"]); diagnostic != nil {
		blockers = append(blockers, diagnostic["code"])
	}
	if row["checklist_complete"] == false && row["coverage_complete"] != true || row["reason"] == "completion_pending" {
		blockers = append(blockers, "checklist_not_accepted")
	}
	saved, err := s.Saved(entry)
	if err != nil {
		blockers = append(blockers, "result_unavailable")
	} else {
		explanation["result_fingerprint"] = saved["fingerprint"]
		if saved["status"] != "complete" {
			blockers = append(blockers, value.String(saved["status"])+"_result")
		}
		if saved["cacheable"] != true {
			blockers = append(blockers, "noncacheable_result")
		}
		if saved["fingerprint"] != c.Fingerprint {
			blockers = append(blockers, "result_fingerprint_mismatch")
		}
	}
	explanation["blockers"] = blockers
	row["explanation"] = explanation
	return row
}
