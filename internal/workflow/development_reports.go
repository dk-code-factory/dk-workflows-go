package workflow

import "github.com/dk-code-factory/dk-workflows-go/internal/config"

const (
	boundedDevelopmentReportVersion          = 1
	developmentAlternativesValidationVersion = 1
)

func developmentAlternativesReviewer(request Request) bool {
	return request.originalComparison && request.Role == "reviewer" &&
		config.CanonicalSkill(request.Invocation.Skill) == "dk-workflows:dk-issue-alternatives"
}

// The ordinary alternatives report remains a raw SDK result. In particular,
// assessments use arbitrary criterion names in their weights and anchors maps.
// Keep the report shape and authoritative Go validators intact.
func boundedDevelopmentReportGuide(request Request) string {
	if request.decisionDelivery == nil || request.retainedCompletionCheck || !developmentAlternativesReviewer(request) {
		return ""
	}
	var fields string
	switch request.BehaviorRole {
	case "assessment":
		fields = "Assessment fields are purpose, scope, rationale, work_type, mandatory_constraints and rubrics. Each rubric needs id, scope, rationale, work_type, evidence, weights and anchors. Key weights and anchors by the same criteria. Supply every positive weight and the 0, 50 and 100 anchor texts. Leave competing approaches, ratings, recommendations and selected_alternative for later stages."
	case "comparison":
		fields = "Comparison fields are rubric, target_revision, alternative_coverage and solutions. For each required approach include id, kind, approach, components, pros, cons, handled_edges, unhandled_edges, production_loc with min, expected, max and reason, complexity, complexity_reason, intrusiveness, intrusiveness_reason, feasible, feasibility_reason, recommended, recommendation_reason, material_doubts, evidence, ratings and rating_evidence for every criterion. Use the retained rubric without copying its weights or anchors into the report. Go calculates totals and handles selection separately."
	case "selection":
		if request.Inputs["answer"] != nil {
			fields = "Resolution fields are mode manual, the exact supplied choice and user_source, reason and rejection_reasons. Include that user_source in evidence and retain the rationale for every rejected option. Refer to the accepted comparison by option ID."
		} else {
			fields = "Selection fields are mode auto, choice, confident, sensitivity and, for a settled choice, reason and rejection_reasons. If only one option is feasible, include the required rejected_alternatives rationale. Refer to the accepted comparison by option ID without repeating it. Leave choice null when support or policy is insufficient."
		}
	default:
		return ""
	}
	return " For this bounded assignment, return one compact JSON object as the entire final response. The original UTF-8 response has a hard 8 KiB (8192-byte) limit. Aim for at most 4500 bytes so all required fields fit. Omit introductory text, progress commentary and Markdown fences. Include complete, summary, findings, evidence and all four checklist entries. Use short source IDs and precise file or result references instead of quoting whole sources. Use one brief reason or reference per item where enough. Keep each distinct requirement and material finding; give it once rather than repeating it in summaries, findings, evidence or the checklist. Report incomplete if required work or evidence cannot be covered within the limit. " + fields
}
