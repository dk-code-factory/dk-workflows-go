package workflow

import "github.com/dk-code-factory/dk-workflows-go/internal/config"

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
	if request.BehaviorRole != "comparison" || request.retainedCompletionCheck || !developmentAlternativesReviewer(request) {
		return ""
	}
	guide := " Each option must address the whole problem. Describe every requested phase, including any deferred repair, and preserve its required order and checkpoints. Apply this rubric to each complete design."
	if request.Inputs["earlier_selected_design"] != nil {
		guide += " Consider earlier_selected_design as a candidate. For that same supported design, reuse option_id and copy all ten design fields verbatim. Independently assess the scope's feasibility, estimates, ratings and evidence. If new evidence requires materially different design fields, give the different proposal its own ID and explain the difference. Score independently; Go handles selection."
	}
	return guide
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
				"If only one option is feasible, a settled automatic choice needs a nonempty string rejected_alternatives explaining why the others are infeasible. "
		}
		fields += "For a settled choice, give a nonempty string reason and a rejection_reasons object mapping each other option ID to its nonempty string reason. Refer to the accepted comparison by option ID without repeating it."
	default:
		return ""
	}
	return " For this bounded assignment, return one compact JSON object as the entire final response. The original UTF-8 response has a hard 8 KiB (8192-byte) limit. Aim for at most 4500 bytes so all required fields fit. Omit introductory text, progress commentary and Markdown fences. Include boolean complete, string summary, a findings array, a nonempty evidence array of source references, and all four checklist entries. Use short source IDs and precise file or result references instead of quoting whole sources. Use one brief reason or reference per item where enough. Keep each distinct requirement and material finding; give it once rather than repeating it in summaries, findings, evidence or the checklist. Report incomplete if required work or evidence cannot be covered within the limit. " + fields
}
