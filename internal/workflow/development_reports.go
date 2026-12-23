package workflow

import (
	"errors"
	"maps"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const (
	boundedDevelopmentReportVersion          = 3
	developmentAlternativesValidationVersion = 1
	developmentComparisonGuideVersion        = 1
)

func developmentAlternativesReviewer(request Request) bool {
	return request.originalComparison && request.Role == "reviewer" &&
		config.CanonicalSkill(request.Invocation.Skill) == "dk-workflows:dk-issue-alternatives"
}

func developmentComparisonGuide(request Request) string {
	if request.BehaviorRole != "comparison" || request.retainedCompletionCheck || !developmentAlternativesReviewer(request) ||
		developmentComparisonPart(request) == comparisonEvidencePart {
		return ""
	}
	guide := " Each option must address the whole problem. Describe every requested phase, including any deferred repair, and preserve its required order and checkpoints. Apply this rubric to each complete design."
	if request.Inputs["earlier_selected_design"] != nil {
		guide += " Consider earlier_selected_design as a candidate. For that same supported design, reuse option_id and copy all ten design fields verbatim. Independently assess the scope's feasibility, estimates, ratings and evidence. If new evidence requires materially different design fields, give the different proposal its own ID and explain the difference. Score independently; Go handles selection."
	}
	return guide
}

func boundedInitialDevelopmentImplementation(request Request) bool {
	return request.initialDevelopmentDraft && request.commitController != nil &&
		request.ID == request.commitController.ID+"/implementation" && request.Role == "implementation" &&
		request.Invocation.Skill == "" && request.decisionDelivery != nil && !request.retainedCompletionCheck
}

func initialDevelopmentOutputSchema() value.Map {
	schema := developmentCompletionOutputSchema()
	checklist := value.Obj(value.Obj(schema["properties"])["checklist"])
	status := value.Obj(value.Obj(value.Obj(checklist["items"])["properties"])["status"])
	status["description"] = "Evaluate only work required for this assigned first stage. Use completed when the item is supported by evidence, including required current validation. Use unfinished for missing current work or proof. Record explicitly deferred later work in evidence or findings."
	return schema
}

func developmentCompletionOutputSchema() value.Map {
	text := value.Map{"type": "string"}
	texts := value.Map{"type": "array", "items": text}
	check := value.Map{"type": "object", "additionalProperties": false, "required": []string{"id", "status"}, "properties": value.Map{
		"id": text, "status": text, "evidence": texts, "reason": text,
	}}
	return value.Map{"type": "object", "additionalProperties": false, "required": []string{"complete", "summary", "findings", "evidence", "checklist"}, "properties": value.Map{
		"complete": value.Map{"type": "boolean"}, "summary": text, "findings": texts, "evidence": texts,
		"checklist": value.Map{"type": "array", "items": check},
	}}
}

// The exact accepted rubric supplies the closed set of keys in both rating
// maps. The schema only governs transport shape; Go still verifies the rubric
// binding, sources, checklist and every scored option.
func developmentComparisonOutputSchema(request Request) (value.Map, error) {
	if !request.hasControllerEvidence("assessment") {
		return nil, errors.New("structured comparison requires the captured assessment")
	}
	rubric, err := alternatives.AssessedRubric(value.Obj(request.Inputs["assessment"]), value.String(request.Inputs["rubric"]))
	if err != nil {
		return nil, err
	}
	if developmentComparisonPart(request) == comparisonEvidencePart {
		schema := developmentCompletionOutputSchema()
		fields := value.Obj(schema["properties"])
		for _, key := range []string{"rubric", "target_revision", "options_binding_sha256"} {
			fields[key] = exactComparisonString(request, key)
		}
		schema["required"] = slices.Sorted(maps.Keys(fields))
		comparisonPartChecklist(fields)
		return schema, nil
	}
	object := func(fields value.Map, required []string) value.Map {
		return value.Map{"type": "object", "properties": fields, "required": required, "additionalProperties": false}
	}
	array := func(items value.Map) value.Map { return value.Map{"type": "array", "items": items} }
	text := value.Map{"type": "string"}
	texts := array(text)
	integer := value.Map{"type": "integer"}
	boolean := value.Map{"type": "boolean"}
	criteria := slices.Sorted(maps.Keys(value.Obj(rubric["weights"])))
	ratings, ratingEvidence := value.Map{}, value.Map{}
	for _, criterion := range criteria {
		ratings[criterion], ratingEvidence[criterion] = integer, text
	}
	option := value.Map{
		"id": text, "kind": value.Map{"type": "string", "enum": []string{"smallest", "alternative"}},
		"production_loc": object(value.Map{"min": integer, "expected": integer, "max": integer, "reason": text},
			[]string{"min", "expected", "max", "reason"}),
		"complexity": integer, "intrusiveness": integer, "feasible": boolean, "recommended": boolean,
		"material_doubts": value.Merge(texts, value.Map{"description": "Only unresolved materially relevant uncertainty, including for infeasible options. Use [] when none. A known missed requirement is a feasibility failure."}),
		"evidence":        texts,
		"ratings":         object(ratings, criteria), "rating_evidence": value.Merge(object(ratingEvidence, criteria), value.Map{
			"description": "For each criterion, give a short supporting fact and cite its source or the report field containing it.",
		}),
	}
	for _, field := range []string{"approach", "components", "pros", "cons", "handled_edges", "unhandled_edges",
		"complexity_reason", "intrusiveness_reason", "recommendation_reason"} {
		option[field] = text
	}
	option["feasibility_reason"] = value.Map{"type": "string", "description": "Explain supported feasibility. Name confirmed conflicts with mandatory requirements here, even when the option has no material doubts."}
	checkEvidence := value.Merge(texts, value.Map{
		"description": "Use short exact source or option-field references when sufficient. Keep supporting explanations in their primary fields and preserve all distinct material support.",
	})
	check := object(value.Map{"id": text, "status": text, "evidence": checkEvidence, "reason": text}, []string{"id", "status"})
	fields := value.Map{
		"complete":  boolean,
		"summary":   value.Merge(text, value.Map{"description": "One brief sentence. Leave scores and supporting explanations in the option fields."}),
		"findings":  value.Merge(texts, value.Map{"description": "Only material findings not already recorded in an option or other report field. Include any distinct material counterevidence."}),
		"evidence":  value.Merge(texts, value.Map{"description": "Short source references; refer to excerpts where already recorded."}),
		"checklist": array(check),
		"rubric":    text, "target_revision": text, "alternative_coverage": text,
		"solutions": array(object(option, slices.Sorted(maps.Keys(option)))),
	}
	if developmentComparisonPart(request) == comparisonOptionsPart {
		fields["rubric"] = exactComparisonString(request, "rubric")
		fields["target_revision"] = exactComparisonString(request, "target_revision")
		comparisonPartChecklist(fields)
		if request.optionChecklist != "" {
			id := value.Map{"type": "string", "enum": slices.Sorted(maps.Keys(comparisonChecklistReferences))}
			completed := object(value.Map{
				"id": id, "status": value.Map{"type": "string", "enum": []string{"completed"}},
				"reason": value.Map{"type": "string", "enum": []string{""}},
				"evidence": value.Map{"type": "array", "minItems": 1,
					"items": value.Map{"type": "string", "enum": []string{"alternative_coverage", "evidence", "findings", "solutions"}}},
			}, []string{"id", "status", "evidence", "reason"})
			if request.optionChecklist == comparisonChecklistSubset {
				delete(value.Obj(completed["properties"]), "reason")
				completed["required"] = []string{"id", "status", "evidence"}
			}
			unfinished := object(value.Map{
				"id": id, "status": value.Map{"type": "string", "enum": []string{"unfinished"}},
				"reason":   text,
				"evidence": texts,
			}, []string{"id", "status", "evidence", "reason"})
			fields["checklist"] = value.Map{"type": "array",
				"items": value.Map{"anyOf": []value.Map{completed, unfinished}}}
		}
	}
	return object(fields, slices.Sorted(maps.Keys(fields))), nil
}

func exactComparisonString(request Request, key string) value.Map {
	return value.Map{"type": "string", "enum": []string{value.String(request.Inputs[key])}}
}

// Codex strict objects require all listed properties. Empty placeholders are
// only for the fields irrelevant to the chosen checklist item status.
func comparisonPartChecklist(fields value.Map) {
	item := value.Obj(value.Obj(fields["checklist"])["items"])
	item["required"] = []string{"id", "status", "evidence", "reason"}
	properties := value.Obj(item["properties"])
	properties["reason"] = value.Map{"type": "string", "description": "Use an empty string for completed items and a reason otherwise."}
}

func boundedDevelopmentReportGuide(request Request) string {
	if structuredDevelopmentAssessment(request) {
		if request.compactAssessment {
			return " Return the native structured assessment. Use distinct criterion IDs, positive integer weights totaling 100, and one short measurable condition for each 0/50/100 anchor. " +
				"Feature rubrics exclude low_loc, low_intrusiveness and change_volume. Record each material fact once in its primary field. In the checklist cite a short exact source, result or report-field reference that points to supporting evidence; one per completed item is enough when it substantiates the item. Include any additional distinct evidence needed. " +
				"Keep all material constraints, counterevidence and gaps. Keep summary and findings brief and avoid repeating evidence. Leave options and selection for later. Aim for at most 7 KiB including JSON overhead. Native text and structured output each have a hard 8 KiB limit. Omit progress commentary and fences."
		}
		return " Return the native structured assessment. Use distinct criterion IDs within each rubric, positive integer weights totaling 100 and explicit 0/50/100 anchor text. Feature rubrics exclude low_loc, low_intrusiveness and change_volume. Keep scope, rationale, constraints and evidence concise without omitting material facts. Leave options and selection for later stages. Keep native text and structured output within 8 KiB each; omit progress commentary and fences."
	}
	if (request.decisionDelivery == nil && developmentComparisonPart(request) == "") || request.retainedCompletionCheck || !developmentAlternativesReviewer(request) {
		return ""
	}
	if developmentComparisonPart(request) == comparisonEvidencePart {
		return " Verify coverage, feasibility, ratings and material evidence. Report incomplete for unresolved material concerns. Copy rubric, target_revision and inputs.options_binding_sha256 exactly. Return the evidence checklist without replacing option fields. Keep both native outputs within 8 KiB."
	}
	if request.nativeOutputSchema != nil && boundedDevelopmentComparison(request) {
		stage := ""
		if developmentComparisonPart(request) == comparisonOptionsPart {
			stage = " This stage owns all option fields and coverage. The evidence phase verifies that analysis. "
		}
		evidence := "Use short source references or an exact option ID and field for completed checklist evidence. State each supporting fact in its primary field. Keep each distinct material finding once and use an empty findings array when all findings are already recorded. Keep summary and coverage brief. "
		if request.optionChecklist != "" {
			evidence = "Checklist references: scope and deliverables cite alternative_coverage or solutions; evidence and validation cite evidence, findings or solutions. Keep source and planned validation facts, novel counterevidence and gaps in those report fields. Keep findings and summary distinct and brief. "
		}
		return stage + " Keep both the native text and structured report within the hard 8 KiB (8192-byte) output limit. Aim for at most 7 KiB including JSON keys, punctuation and escapes. Omit progress commentary and fences. " +
			evidence +
			"Keep all required option facts, scores, distinct material evidence and counterevidence, and any required verbatim design fields. Give a short supporting fact and reference for each score and feasibility finding. " +
			"Copy rubric and target_revision exactly. Compare at least two distinct approaches, including smallest and alternative. Use ordered nonnegative LOC bounds and scores from 0 to 100. " +
			"Put known failures to meet mandatory requirements in feasibility_reason. Use material_doubts only for unresolved material uncertainty, even about infeasible options. Return [] if there is no such uncertainty. Go computes totals and selection. Report incomplete if material work or evidence is missing."
	}
	var fields string
	switch request.BehaviorRole {
	case "assessment":
		fields = "Assessment fields purpose, scope and rationale are nonempty strings. " +
			"Set work_type to exactly \"small_fix\", \"feature\" or \"mixed\". " +
			"Use an array of strings for mandatory_constraints, and a nonempty array of objects for rubrics. " +
			"Each rubric needs a distinct string id, nonempty string scope and rationale, and a nonempty array of source-reference strings in evidence. " +
			"Rubric work_type is exactly \"small_fix\" or \"feature\". Match the assessment type or include both types for mixed work. " +
			"For each rubric, weights is an object mapping criterion names to positive integers totaling 100. " +
			"anchors is an object with the same criterion keys, each mapping to an object with exactly \"0\", \"50\", \"100\" and nonempty string descriptions for all three. " +
			"Feature rubrics exclude low_loc, low_intrusiveness and change_volume. Leave competing approaches, ratings, recommendations and selected_alternative for later stages."
	case "comparison":
		fields = "Copy the supplied string rubric and target_revision exactly. Provide a nonempty string alternative_coverage and a solutions array with at least two distinct approaches. " +
			"Include a solution of kind \"smallest\" and one of kind \"alternative\". Use these exact kind strings and a distinct nonempty string id for each solution. " +
			"Each solution needs nonempty strings approach, components, pros, cons, handled_edges, unhandled_edges, complexity_reason, intrusiveness_reason, feasibility_reason and recommendation_reason. " +
			"production_loc is an object with integers 0 <= min <= expected <= max and a nonempty string reason. " +
			"complexity and intrusiveness are integers from 0 to 100. feasible and recommended are JSON booleans. " +
			"Record confirmed failures to meet requirements in feasibility_reason with evidence. Use material_doubts only for unresolved materially relevant uncertainty, including in infeasible options; supply an array of nonempty strings, or [] if none. evidence is a nonempty array of source-reference strings. " +
			"ratings and rating_evidence are objects keyed by exactly the retained rubric criteria: use integer ratings from 0 to 100 and a nonempty evidence string for each. " +
			"Use the retained rubric without copying its weights or anchors into the report. Go calculates totals and handles selection separately."
	case "selection":
		if request.Inputs["answer"] != nil {
			fields = "For sourced resolution, set mode to \"manual\". Copy the exact supplied choice and user_source as nonempty strings and include that user_source in evidence. "
		} else {
			fields = "For automatic evaluation, set mode to \"auto\", confident to a JSON boolean and sensitivity to a nonempty string explaining the choice's robustness. " +
				"Choice is a compared option ID string or null. Leave choice null when support or policy is insufficient. " +
				"For a settled sole-feasible choice, both rejected_alternatives and rejection_reasons are required. Use a short nonempty rejected_alternatives string summarizing why the other options are infeasible. "
		}
		fields += "For a settled choice, give a nonempty string reason and a rejection_reasons object mapping each other option ID to its nonempty string reason. Refer to the accepted comparison by option ID without repeating it."
	default:
		return ""
	}
	return " For this bounded assignment, return one compact JSON object as the entire final response. The original UTF-8 response has a hard 8 KiB (8192-byte) limit. Aim for at most 4500 bytes so all required fields fit. Omit introductory text, progress commentary and Markdown fences. Include boolean complete, string summary, a findings array, a nonempty evidence array of source references, and all four checklist entries. Use short source IDs and precise file or result references instead of quoting whole sources. Use one brief reason or reference per item where enough. Keep each distinct requirement and material finding; give it once rather than repeating it in summaries, findings, evidence or the checklist. Report incomplete if required work or evidence cannot be covered within the limit. " + fields
}
