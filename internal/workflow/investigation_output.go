package workflow

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// investigationOutputSchema describes the fields the investigator supplies.
// Decision IDs, dates, status and other controller-owned history are applied
// by the existing discovery and maintenance paths.
func investigationOutputSchema(phase string) value.Map {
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
	if phase != "discover" {
		fields["findings"], fields["evidence"] = texts, texts
		required = append(required, "findings", "evidence")
	}
	switch phase {
	case "plan-areas":
		fields["areas"] = array(object(value.Map{
			"id": text, "revision": integer, "name": text, "description": text,
			"aliases": texts, "includes": texts, "commonly_confused_behavior": texts, "anchors": texts, "related": texts,
		}, "id", "revision", "name", "description", "includes", "commonly_confused_behavior"))
		required = append(required, "areas")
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
		fields["candidates"] = array(object(value.Map{
			"id": text, "constraint": text, "rationale": text, "unsafe_simplification": text, "consequence": text,
			"scope": scope, "sources": texts, "counterevidence": texts, "historical_sources": texts,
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
