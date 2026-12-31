package tasks

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const (
	reviewOwner = "dk-workflows:dk-pr-review"
	fixOwner    = "dk-workflows:dk-pr-fix"
)

// LegacyAlternativeStages collects original records and recovery diagnostics
// from one manifest snapshot. No execution or approval is inferred.
func (s *Store) LegacyAlternativeStages(consumer string) (value.Map, error) {
	if consumer != reviewOwner && consumer != fixOwner {
		return nil, errors.New("expected a PR review or fix consumer")
	}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	entries := value.Obj(m["entries"])
	route := alternativeRoute(entries, consumer, nil, true)
	if route == nil || route["kind"] != "alternatives" {
		return nil, errors.New("no retained whole-problem alternatives route")
	}
	owner := value.String(route["owner"])
	if owner != reviewOwner && owner != fixOwner {
		return nil, errors.New("invalid alternatives owner")
	}
	stages := value.Map{}
	for _, raw := range entries {
		entry := value.Obj(raw)
		managed := value.Obj(entry["managed"])
		if alternativeKind(managed) != "alternatives" || alternativeOwner(managed) != owner {
			continue
		}
		stage := value.String(managed["stage"])
		if stage == "" || stages[stage] != nil {
			return nil, errors.New("unknown or ambiguous retained alternatives stage")
		}
		record, err := s.historicalAlternative(entry)
		row := value.Map{"key": entry["key"], "record": record, "managed": managed, "components": entry["components"]}
		if err != nil {
			row["problem"] = err.Error()
		}
		stages[stage] = row
	}
	return value.Map{"owner": owner, "stages": stages}, nil
}
