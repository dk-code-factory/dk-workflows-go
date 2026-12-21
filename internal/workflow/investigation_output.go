package workflow

import (
	"errors"
	"fmt"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// investigationOutputSchema describes the fields the investigator supplies.
// Decision IDs, dates, status and other controller-owned history are applied
// by the existing discovery and maintenance paths.
func investigationOutputSchema(phase string, staleSupportingSources []string) value.Map {
	text := value.Map{"type": "string"}
	boolean := value.Map{"type": "boolean"}
	integer := value.Map{"type": "integer"}
	array := func(items value.Map) value.Map { return value.Map{"type": "array", "items": items} }
	object := func(properties value.Map, required ...string) value.Map {
		schema := value.Map{"type": "object", "additionalProperties": false, "properties": properties}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	texts := array(text)
	fields := value.Map{"complete": boolean, "summary": text}
	required := []string{"complete", "summary"}
	if phase == "plan-areas" || phase == "maintenance" {
		fields["findings"], fields["evidence"] = texts, texts
		required = append(required, "findings", "evidence")
	}
	switch phase {
	case "semantic-search":
		return object(value.Map{
			"complete": boolean,
			"matched_ids": value.Map{"type": "array", "items": text,
				"description": "Copy exact IDs from the supplied fragments, including plausible or uncertain matches."},
			"summary": value.Map{"type": "string", "description": "One short sentence only when the assigned search cannot be completed."},
		}, "complete", "matched_ids")
	case "plan-areas":
		fields["areas"] = array(object(value.Map{
			"id": text, "revision": integer, "name": text, "description": text,
			"aliases": texts, "includes": texts, "commonly_confused_behavior": texts, "anchors": texts, "related": texts,
		}, "id", "revision", "name", "description", "includes", "commonly_confused_behavior"))
		required = append(required, "areas")
	case "origins", "verify", "reconcile":
		kind := value.Map{"type": "string", "enum": []string{"boundary", "intent", "contradiction"}}
		fields["sources"], fields["counterevidence"] = texts, texts
		fields["questions"] = array(object(value.Map{
			"kind": kind, "text": text, "decisions": texts, "proofs": texts,
		}, "text"))
		switch phase {
		case "verify":
			fields["supported"], fields["explanation"] = boolean, text
			fields["authority_source"], fields["authority_quote"] = text, text
			if len(staleSupportingSources) > 0 {
				fields["replaced_sources"] = array(value.Map{"type": "string", "enum": staleSupportingSources})
			}
		case "reconcile":
			fields["supersedes"] = texts
			fields["supersession_source"], fields["supersession_quote"] = text, text
		}
	case "discover", "maintenance":
		selector := object(value.Map{"kind": text, "path": text}, "kind", "path")
		area := object(value.Map{"id": text, "revision": integer}, "id", "revision")
		clause := object(value.Map{
			"paths": array(selector), "areas": array(area), "conditions": texts, "exclusions": array(selector),
			"excluded_conditions": texts, "branches": texts, "versions": texts, "repository_wide": boolean,
		})
		// Clauses must contain a material selector or an explicit repository-wide
		// statement. Scope.Validate checks that rule and the referenced catalog.
		scope := object(value.Map{"statement": text, "clauses": array(clause)}, "statement", "clauses")
		sourceIDs := array(value.Map{"type": "string", "pattern": decisions.SourceIDPattern})
		fields["candidates"] = array(object(value.Map{
			"id": text, "constraint": text, "rationale": text, "unsafe_simplification": text, "consequence": text,
			"scope": scope, "sources": sourceIDs, "counterevidence": sourceIDs, "historical_sources": sourceIDs,
		}, "id", "constraint", "rationale", "unsafe_simplification", "consequence", "scope", "sources"))
		question := array(object(value.Map{
			"kind": text, "text": text, "decisions": texts, "proofs": texts,
		}, "kind", "text", "decisions", "proofs"))
		phaseQuestions := "boundaries"
		if phase == "maintenance" {
			phaseQuestions = "questions"
		}
		fields[phaseQuestions] = question
		required = append(required, "candidates", phaseQuestions)
	default:
		return nil
	}
	return object(fields, required...)
}

func validateAssignedSourceReplacements(report value.Map, staleSupportingSources []string) error {
	raw, present := report["replaced_sources"]
	if !present {
		return nil
	}
	replacements, ok := raw.([]any)
	if !ok {
		return errors.New("replaced_sources must be an array of assigned stale supporting source IDs")
	}
	seen := map[string]bool{}
	for _, replacement := range replacements {
		id := value.String(replacement)
		if !slices.Contains(staleSupportingSources, id) {
			return fmt.Errorf("replacement source %q is not an assigned stale supporting source", id)
		}
		if seen[id] {
			return fmt.Errorf("duplicate replacement source %q", id)
		}
		seen[id] = true
	}
	return nil
}

func decodeClaudeSemanticSearchReport(original string) (value.Map, error) {
	report, err := value.Object([]byte(original))
	if err != nil {
		return nil, err
	}
	_, complete := report["complete"].(bool)
	_, matches := report["matched_ids"].([]any)
	fields := 2
	if summary, present := report["summary"]; present {
		if _, ok := summary.(string); !ok {
			return nil, errors.New("structured semantic search requires a string blocker summary when supplied")
		}
		fields++
	}
	if !complete || !matches || len(report) != fields {
		return nil, errors.New("structured semantic search requires explicit completion and a matched_ids array")
	}
	report["findings"], report["evidence"] = []any{}, []any{}
	return report, nil
}

// Claude discovery carries every material statement and proof in its candidate
// or boundary record. The generic report arrays are local envelope fields.
func decodeClaudeDiscoveryReport(original string) (value.Map, error) {
	report, err := value.Object([]byte(original))
	if err != nil {
		return nil, err
	}
	_, complete := report["complete"].(bool)
	_, summary := report["summary"].(string)
	_, candidates := report["candidates"].([]any)
	_, boundaries := report["boundaries"].([]any)
	if len(report) != 4 || !complete || !summary || !candidates || !boundaries {
		return nil, errors.New("structured discovery requires completion, summary, candidates and boundaries")
	}
	report["findings"], report["evidence"] = []any{}, []any{}
	return report, nil
}

// The controller shares these question records across candidate phases. Keep
// proof handles and the phase's own fields in the normalized report. An absent
// questions array has the same meaning as an explicit empty array.
func decodeClaudeCandidateReview(original string) (value.Map, error) {
	report, err := value.Object([]byte(original))
	if err != nil {
		return nil, err
	}
	if _, ok := report["complete"].(bool); !ok {
		return nil, errors.New("structured candidate report requires completion")
	}
	if _, ok := report["summary"].(string); !ok {
		return nil, errors.New("structured candidate report requires a summary")
	}
	if raw, present := report["questions"]; present {
		questions, ok := raw.([]any)
		if !ok {
			return nil, errors.New("structured candidate report requires a questions array")
		}
		for _, item := range questions {
			if !value.Text(value.Obj(item)["text"]) {
				return nil, errors.New("structured investigation question requires nonempty text")
			}
		}
	} else {
		report["questions"] = []any{}
	}
	report["findings"], report["evidence"] = []any{}, []any{}
	return report, nil
}
