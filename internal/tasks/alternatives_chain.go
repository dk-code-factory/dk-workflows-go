package tasks

import (
	"errors"
	"path/filepath"
	"strings"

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
	if impact := value.Obj(stages["impact"]); impact != nil && impact["problem"] == nil {
		inputs := value.Obj(value.Obj(impact["components"])["inputs"])
		expected := value.Obj(inputs["alternatives_selection"])
		if expected == nil {
			expected = value.Obj(inputs["architecture_selection"])
		}
		if expected != nil {
			selection := value.Obj(stages["selection"])
			path, err := s.impactSelection(value.Obj(entries[value.String(selection["key"])]), expected)
			if err != nil {
				impact["problem"] = err.Error()
			} else {
				impact["selection_reference"] = path
			}
		}
	}
	return value.Map{"owner": owner, "stages": stages}, nil
}

// impactSelection returns only the originally consumed immutable file. It
// never promotes a superseded selection to current task coverage.
func (s *Store) impactSelection(entry, expected value.Map) (string, error) {
	path, _, err := s.originalDependency(entry, expected)
	return path, err
}

func (s *Store) originalDependency(entry, expected value.Map) (string, value.Map, error) {
	for _, raw := range value.List(entry["attempts"]) {
		attempt := value.Obj(raw)
		name := value.String(attempt["result"])
		if attempt["status"] != "complete" || name == "" || filepath.Base(name) != name || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(s.Root, "results", name)
		captured, err := Resource(path)
		if err != nil || !value.Equal(captured, expected) {
			continue
		}
		ref := value.Map{"file": name, "hash": strings.TrimSuffix(name, ".json"), "fingerprint": attempt["fingerprint"]}
		saved, err := s.Saved(value.Map{"key": entry["key"], "result": ref})
		if err != nil || saved["status"] != "complete" || saved["claim"] != attempt["id"] {
			return "", nil, errors.New("damaged original dependency result")
		}
		return path, value.Obj(saved["normalized"]), nil
	}
	return "", nil, errors.New("missing original dependency")
}
