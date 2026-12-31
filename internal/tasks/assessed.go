package tasks

import (
	"errors"
	"regexp"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var decisionID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$")

// AssessedIdentity derives the pinned provider and task ID for a decision.
// The shared purpose assessment has one store key across both consumers.
func AssessedIdentity(owner, stage, decision string) (string, string, error) {
	var prefix, provider string
	switch owner {
	case reviewOwner:
		prefix, provider = "pr-architectural-", "dk-workflows:dk-pr-alternatives"
	case fixOwner:
		prefix, provider = "issue-implementation-", "dk-workflows:dk-issue-alternatives"
	default:
		return "", "", errors.New("invalid assessed alternatives owner")
	}
	switch stage {
	case "comparison", "selection":
		if !decisionID.MatchString(decision) {
			return "", "", errors.New("stable decision ID required")
		}
		prefix += decision + "-"
	case "assessment", "inventory", "interactions", "alignment", "verification":
		if decision != "" {
			return "", "", errors.New("decision only applies to comparison or selection")
		}
	default:
		return "", "", errors.New("invalid assessed stage")
	}
	if stage == "assessment" {
		return "pr-purpose-assessment", provider, nil
	}
	return prefix + stage, provider, nil
}

// AssessedStages reads one consistent manifest and preserves any unfinished
// stage as a recovery obligation for the coordinator.
func (s *Store) AssessedStages(consumer string) (value.Map, error) {
	if _, _, err := AssessedIdentity(consumer, "assessment", ""); err != nil {
		return nil, err
	}
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	return s.assessedStages(consumer, value.Obj(m["entries"]))
}

func (s *Store) assessedStages(consumer string, entries value.Map) (value.Map, error) {
	route := alternativeRoute(entries, consumer, nil, true)
	owner := consumer
	if route != nil {
		if route["kind"] != "assessed-alternatives" {
			return nil, errors.New("resume the retained whole-problem chain")
		}
		owner = value.String(route["owner"])
	}
	stages := value.Map{}
	for key, raw := range entries {
		entry := value.Obj(raw)
		managed := value.Obj(entry["managed"])
		stage, decision := value.String(managed["stage"]), value.String(managed["decision"])
		if alternativeKind(managed) != "assessed-alternatives" || stage != "assessment" && alternativeOwner(managed) != owner {
			continue
		}
		task, provider, err := AssessedIdentity(alternativeOwner(managed), stage, decision)
		if err != nil {
			return nil, err
		}
		label := stage
		if decision != "" {
			label += ":" + decision
		}
		if stages[label] != nil || Key(s.Subject, task, provider, nil) != key {
			return nil, errors.New("ambiguous or misplaced alternatives stage")
		}
		components := value.Obj(entry["components"])
		assigned := value.Obj(value.Obj(components["options"])["assessed_alternatives"])
		expected := owner
		if stage == "assessment" {
			expected = "assessment-controller"
		}
		row := value.Map{"key": key, "managed": managed, "components": components, "assigned": assigned}
		record, err := s.historicalAlternative(entry)
		switch {
		case err != nil:
			row["problem"] = err.Error()
		case assigned["owner"] != expected:
			row["problem"] = "changed assessment owner"
		default:
			row["record"] = record
		}
		stages[label] = row
	}
	if len(stages) == 1 && stages["assessment"] != nil {
		owner = consumer
	}
	return value.Map{"owner": owner, "stages": stages}, nil
}
