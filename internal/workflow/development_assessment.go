package workflow

import (
	"errors"
	"maps"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const (
	developmentAssessmentControl       = "go_development_assessment_output"
	developmentAssessmentPromptControl = "go_development_assessment_prompt"
	developmentAssessmentCompactPrompt = 1
)
const structuredAssessmentInstruction = "Assess the complete issue purpose and requirements using the supplied assessment_prompt and scoring guidance. Return scoped rubrics with a criteria array of distinct id, weight and 0/50/100 anchors rows. Match rubric work_type to the assessment or include both types for mixed work. Include evidence and the completion checklist. Do no implementation or external mutations."

func structuredDevelopmentAssessment(request Request) bool {
	return request.structuredAssessment && !request.retainedCompletionCheck &&
		request.BehaviorRole == "assessment" && request.policyRoot != "" &&
		request.ID == request.policyRoot+"/issue-alternatives/assessment" && developmentAlternativesReviewer(request)
}

func developmentAssessmentOutputSchema() value.Map {
	schema := developmentCompletionOutputSchema()
	fields := value.Obj(schema["properties"])
	text := value.Map{"type": "string"}
	texts := value.Map{"type": "array", "items": text}
	object := func(fields value.Map) value.Map {
		return value.Map{"type": "object", "properties": fields, "required": slices.Sorted(maps.Keys(fields)), "additionalProperties": false}
	}
	anchors := object(value.Map{"0": text, "50": text, "100": text})
	criterion := object(value.Map{"id": text, "weight": value.Map{"type": "integer"}, "anchors": anchors})
	rubric := object(value.Map{
		"id": text, "scope": text, "rationale": text, "evidence": texts,
		"work_type": value.Map{"type": "string", "enum": []string{"small_fix", "feature"}},
		"criteria":  value.Map{"type": "array", "items": criterion},
	})
	fields["purpose"], fields["scope"], fields["rationale"] = text, text, text
	fields["work_type"] = value.Map{"type": "string", "enum": []string{"small_fix", "feature", "mixed"}}
	fields["mandatory_constraints"] = texts
	fields["rubrics"] = value.Map{"type": "array", "items": rubric}
	schema["required"] = slices.Sorted(maps.Keys(fields))
	return schema
}

// Project only the rubric representation for the existing Go assessment,
// scoring and comparison bindings. The native wire report remains unchanged.
func developmentAssessmentReport(report value.Map, version any) (value.Map, error) {
	switch version {
	case nil:
		return report, alternatives.Assessment(report)
	case tasks.StructuredDevelopmentAssessmentVersion:
	default:
		return nil, errors.New("unsupported development assessment output contract")
	}
	projected := value.Obj(value.Clone(report))
	for _, raw := range value.List(projected["rubrics"]) {
		rubric := value.Obj(raw)
		criteria := value.List(rubric["criteria"])
		_, weightsPresent := rubric["weights"]
		_, anchorsPresent := rubric["anchors"]
		if len(criteria) == 0 || weightsPresent || anchorsPresent {
			return nil, errors.New("structured assessment requires criterion rows only")
		}
		weights, anchors := value.Map{}, value.Map{}
		for _, entry := range criteria {
			row := value.Obj(entry)
			id := value.String(row["id"])
			_, duplicate := weights[id]
			if len(row) != 3 || !value.Text(id) || row["weight"] == nil || value.Obj(row["anchors"]) == nil || duplicate {
				return nil, errors.New("structured assessment requires distinct criterion IDs, weights and anchors")
			}
			weights[id], anchors[id] = row["weight"], row["anchors"]
		}
		delete(rubric, "criteria")
		rubric["weights"], rubric["anchors"] = weights, anchors
	}
	return projected, alternatives.Assessment(projected)
}

func claimedDevelopmentAssessment(out Outcome, version any) (value.Map, error) {
	if !value.Equal(out.NativeEvidence["output_contract"], version) {
		return nil, errors.New("development assessment differs from its pinned native output contract")
	}
	return developmentAssessmentReport(out.Report, version)
}
