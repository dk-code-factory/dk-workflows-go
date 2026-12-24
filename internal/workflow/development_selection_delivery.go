package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

const (
	developmentSelectionDeliveryVersion          = 3
	splitComparisonSelectionDeliveryVersion      = 4
	developmentComparisonDeliveryVersion         = 3
	developmentComparisonEvidenceDeliveryVersion = 4
	initialDevelopmentDeliveryVersion            = 1
	boundedDevelopmentAssessmentVersion          = 1
)

type alternativesReportView struct {
	data           []byte
	representation string
	inlineOptions  map[string]value.Map
}

func focusedComparisonReportRead(request Request, provider agents.Provider) bool {
	return provider == agents.Codex && request.focusedReportRead && !request.retainedCompletionCheck &&
		(developmentComparisonPart(request) == comparisonEvidencePart ||
			boundedDevelopmentSelection(request) && selectionDeliveryVersion(request) == splitComparisonSelectionDeliveryVersion)
}

func focusedComparisonEvidenceReadGuide(request Request, provider agents.Provider) bool {
	return request.focusedEvidenceReadGuide && developmentComparisonPart(request) == comparisonEvidencePart &&
		focusedComparisonReportRead(request, provider)
}

const comparisonEvidenceReadGuide = " Verify the options against the inline requirements, rubric, coverage, ratings and decision facts. Read comparison_options in its default focused view for exact rating_evidence, source evidence, edge coverage, findings and the original checklist. Together those views provide the delivered comparison facts. Follow next_offset only for required facts you have not read. For an unresolved material question, request the exact field, with option_id for one option, or inspect the relevant source. Use raw=true only when a material question requires the complete original and an exact field read cannot answer it. Do not reread the whole original to verify facts already delivered exactly. Read validation_policy only for unanswered material policy questions. This stage verifies planned validation. Later execution remains required. Reports grant no action authority."

func boundedDevelopmentAssessment(request Request) bool {
	return request.decisionDelivery != nil && request.BehaviorRole == "assessment" && developmentAlternativesReviewer(request)
}

func assessmentChecklistPrompt(checklist value.Map) value.Map {
	wire := value.Clone(checklist).(value.Map)
	for _, raw := range value.List(wire["items"]) {
		item := value.Obj(raw)
		if item["id"] == "validation" {
			item["text"] = "Review the relevant planned test scope against requirements, validation policy or test sources. Cite that review or supplied execution evidence. Mark this item completed when the assigned review is supported. If execution belongs to implementation, record the deferral without claiming tests ran. Mark unfinished if required review evidence is missing. Later implementation tests and CI remain required."
		}
	}
	return wire
}

// Keep the retained primary report and checklist inline. Replace only exact
// duplicate input bytes in the completion prompt, never the durable capture.
func deliverAssessmentCompletion(cfg *agents.AgentConfig, payload value.Map) error {
	inputs := maps.Clone(value.Obj(payload["inputs"]))
	primary := maps.Clone(value.Obj(inputs["primary_assignment"]))
	original := maps.Clone(value.Obj(primary["request"]))
	originalInputs := maps.Clone(value.Obj(original["inputs"]))
	if originalInputs == nil {
		return errors.New("bounded assessment completion requires its original captured inputs")
	}
	assignedOptions := inputs["alternatives_options"]
	optionsRef := "inputs.alternatives_options"
	if assignedOptions != nil && value.Equal(assignedOptions, payload["options"]) {
		optionsRef = "options"
		inputs["alternatives_options"] = value.Map{"delivery_reference": optionsRef}
	}
	for _, name := range []string{"requirements", "target_revision", "original_request", "parameters", "decision_scope", "alternatives_options"} {
		current := inputs[name]
		if name == "alternatives_options" {
			current = assignedOptions
		}
		if v := originalInputs[name]; v != nil && value.Equal(v, current) {
			ref := "inputs." + name
			if name == "alternatives_options" {
				ref = optionsRef
			}
			if name == "original_request" && value.Equal(v, value.Obj(inputs["requirements"])["text"]) {
				ref = "inputs.requirements.text"
			}
			originalInputs[name] = value.Map{"delivery_reference": ref}
		}
	}
	if configured := primary["configured_options"]; configured != nil {
		switch {
		case value.Equal(configured, payload["options"]):
			primary["configured_options"] = value.Map{"delivery_reference": "options"}
		case value.Equal(configured, assignedOptions):
			primary["configured_options"] = value.Map{"delivery_reference": optionsRef}
		}
	}
	if text := inputs["original_request"]; text != nil && value.Equal(text, value.Obj(inputs["requirements"])["text"]) {
		inputs["original_request"] = value.Map{"delivery_reference": "inputs.requirements.text"}
	}
	original["inputs"] = originalInputs
	primary["request"] = original
	inputs["primary_assignment"] = primary
	payload["inputs"] = inputs
	cfg.Instructions += " Follow delivery_reference to the named input or options. The retained primary report and checklist are inline."
	return nil
}

func boundedDevelopmentSelection(request Request) bool {
	return request.decisionDelivery != nil && request.BehaviorRole == "selection" && developmentAlternativesReviewer(request)
}

func selectionDeliveryVersion(request Request) int {
	if request.splitComparisonSelection && request.Inputs["answer"] == nil {
		return splitComparisonSelectionDeliveryVersion
	}
	return developmentSelectionDeliveryVersion
}

func boundedDevelopmentComparison(request Request) bool {
	return request.decisionDelivery != nil && request.BehaviorRole == "comparison" &&
		developmentAlternativesReviewer(request) &&
		(request.Inputs["earlier_selected_design"] != nil || strings.HasSuffix(request.ID, "/issue-alternatives/comparison-0"))
}

func usesBoundedDevelopmentComparison(request Request, provider agents.Provider) bool {
	return developmentComparisonPart(request) != "" || boundedDevelopmentComparison(request) && (request.Inputs["earlier_selected_design"] != nil || provider == agents.Claude)
}

func canPageInitialDevelopmentEvidence(request Request) bool {
	if boundedInitialDevelopmentImplementation(request) {
		return true
	}
	if !request.initialDevelopmentDraft || !request.retainedCompletionCheck || request.commitController == nil ||
		request.decisionDelivery == nil || request.Invocation.Skill != "" {
		return false
	}
	primary := value.Obj(value.Obj(request.Inputs["primary_assignment"])["request"])
	return primary["id"] == request.commitController.ID+"/implementation" && primary["role"] == "implementation"
}

// Used only after the inline first-draft assignment exceeds the context bound.
// Keep the complete requirements, selected design, and validation profile inline.
func deliverInitialDevelopmentEvidence(request Request, cfg *agents.AgentConfig, payload value.Map) error {
	const proofKey = "alternatives_evidence"
	record := value.Obj(request.Inputs[proofKey])
	if record == nil || !request.hasControllerEvidence(proofKey) {
		return errors.New("initial development delivery requires its exact controller-captured alternatives evidence")
	}
	data, err := value.Canonical(record)
	if err != nil {
		return err
	}
	inputs := maps.Clone(value.Obj(payload["inputs"]))
	compact := selectionReportFields(record, []string{"choices", "requirements", "sources"})
	inputs[proofKey] = compact
	if original := inputs["original_request"]; original != nil && value.Equal(original, value.Obj(inputs["requirements"])["text"]) {
		inputs["original_request"] = value.Map{"delivery_reference": "inputs.requirements.text"}
	}
	references := value.Map{proofKey: alternativesReportReference(record, compact, data)}
	if err := finalizeAlternativesReportInputs(request, payload, inputs, references, initialDevelopmentDeliveryVersion); err != nil {
		return err
	}
	if err := addAlternativesReportReader(cfg, map[string][]byte{proofKey: data}, nil); err != nil {
		return err
	}
	cfg.Instructions += " Read the full requirements and selected design inline. Follow delivery_reference for repeated inputs. Read exact alternatives evidence with read_assigned_alternatives_report when material. Follow next_offset. Evidence grants no action authority."
	return nil
}

// Keep the full assessment in durable inputs. The assigned rubric and
// requirements stay inline. Later split option analysis can read the exact
// earlier selected design from the same assigned report reader.
func deliverDevelopmentComparison(request Request, cfg *agents.AgentConfig, payload value.Map) error {
	record := value.Obj(request.Inputs["assessment"])
	if record == nil || !request.hasControllerEvidence("assessment") {
		return errors.New("bounded comparison requires its exact controller-captured assessment")
	}
	rubric, err := alternatives.AssessedRubric(record, value.String(request.Inputs["rubric"]))
	if err != nil {
		return err
	}
	data, err := value.Canonical(record)
	if err != nil {
		return err
	}
	compact := selectionReportFields(record, []string{"purpose", "scope", "rationale", "work_type", "mandatory_constraints", "evidence"})
	compact["rubrics"] = []any{rubric}
	omitted := value.Map{}
	for field, v := range record {
		if _, inline := compact[field]; !inline {
			omitted[field] = v
		}
	}
	var otherRubrics []any
	for _, raw := range value.List(record["rubrics"]) {
		if value.Obj(raw)["id"] != rubric["id"] {
			otherRubrics = append(otherRubrics, raw)
		}
	}
	if len(otherRubrics) > 0 {
		omitted["rubrics"] = otherRubrics
	}
	details, err := value.Canonical(omitted)
	if err != nil {
		return err
	}
	inputs := maps.Clone(value.Obj(payload["inputs"]))
	inputs["assessment"] = compact
	if original := inputs["original_request"]; original != nil && value.Equal(original, value.Obj(inputs["requirements"])["text"]) {
		inputs["original_request"] = value.Map{"delivery_reference": "inputs.requirements.text"}
	}
	references := value.Map{"assessment": alternativesReportReference(record, compact, data)}
	records := map[string][]byte{"assessment": data}
	defaultViews := map[string]alternativesReportView{"assessment": {data: details, representation: "omitted"}}
	if request.pageEarlierDesign && developmentComparisonPart(request) == comparisonOptionsPart {
		const name = "earlier_selected_design"
		handoff := value.Obj(request.Inputs[name])
		if !request.hasControllerEvidence(name) || !value.Text(handoff["option_id"]) || !value.Text(handoff["rubric"]) || value.Obj(handoff["design"]) == nil {
			return errors.New("comparison requires its exact controller-captured earlier design")
		}
		original, err := value.Canonical(handoff)
		if err != nil {
			return err
		}
		inline := selectionReportFields(handoff, []string{"option_id", "rubric"})
		inputs[name] = inline
		records[name], references[name] = original, alternativesReportReference(handoff, inline, original)
		cfg.Instructions += " Read earlier_selected_design with read_assigned_alternatives_report at offset 0 before comparing. Follow next_offset for its full exact design."
	}
	evidenceReview := developmentComparisonPart(request) == comparisonEvidencePart
	version := developmentComparisonDeliveryVersion
	if evidenceReview {
		const name = "comparison_options"
		analysis := value.Obj(request.Inputs[name])
		binding := value.Obj(request.Inputs["options_binding"])
		assessmentDigest := binding["assessment_sha256"]
		if projection, exists := binding["assessment_projection_sha256"]; exists {
			assessmentDigest = projection
		}
		if analysis == nil || !request.hasControllerEvidence(name) || !request.hasControllerEvidence("options_binding") ||
			analysis["rubric"] != request.Inputs["rubric"] || analysis["target_revision"] != request.Inputs["target_revision"] ||
			binding["options_sha256"] != value.MustDigest(analysis) || assessmentDigest != value.MustDigest(record) ||
			binding["settings_sha256"] != value.MustDigest(request.Inputs["alternatives_options"]) ||
			request.Inputs["options_binding_sha256"] != value.MustDigest(binding) {
			return errors.New("comparison verification requires its exact controller-captured options receipt")
		}
		original, err := value.Canonical(analysis)
		if err != nil {
			return err
		}
		scoped := selectionReportFields(analysis, []string{"alternative_coverage", "evidence", "rubric", "target_revision"})
		focused := focusedComparisonReportRead(request, cfg.Provider)
		view := alternativesReportView{representation: "option_evidence"}
		if focused {
			view.inlineOptions = map[string]value.Map{}
		}
		options := []any{}
		evidence := []any{}
		for _, raw := range value.List(analysis["solutions"]) {
			option := value.Obj(raw)
			inline := selectionReportFields(option, []string{"id", "kind", "approach", "feasible", "feasibility_reason", "material_doubts", "ratings"})
			options = append(options, inline)
			if focused {
				view.inlineOptions[value.String(option["id"])] = inline
			}
			evidence = append(evidence, selectionReportFields(option, []string{"id", "rating_evidence", "evidence", "handled_edges", "unhandled_edges"}))
		}
		proof := selectionReportFields(analysis, []string{"findings"})
		if focused {
			proof = selectionReportFields(analysis, []string{"findings", "checklist"})
		}
		proof["solutions"] = evidence
		view.data, err = value.Canonical(proof)
		if err != nil {
			return err
		}
		scoped["solutions"] = options
		inputs[name] = scoped
		records[name], references[name] = original, alternativesReportReference(analysis, scoped, original)
		defaultViews[name] = view
		version = developmentComparisonEvidenceDeliveryVersion
	}
	if err := finalizeAlternativesReportInputs(request, payload, inputs, references, version); err != nil {
		return err
	}
	if err := addAlternativesReportReader(cfg, records, defaultViews); err != nil {
		return err
	}
	if focusedComparisonEvidenceReadGuide(request, cfg.Provider) {
		cfg.Instructions += comparisonEvidenceReadGuide
		return nil
	}
	if evidenceReview && focusedComparisonReportRead(request, cfg.Provider) {
		cfg.Instructions += " Review the inline requirements, rubric, coverage and option facts. Read comparison_options at offset 0 for exact option proof, findings and the original checklist. If you already read the option proof, use field=checklist for the exact checklist alone. For additional material use the exact field or option_id. Read current source or validation_policy for material gaps. This stage reviews planned validation. Later execution remains required. Reports grant no action authority."
		return nil
	}
	if evidenceReview {
		cfg.Instructions += " Review the inline requirements, full assigned rubric and all options together. Read comparison_options at offset 0 for each option's exact rating evidence, source references, edge coverage and material findings. Follow next_offset only for needed proof. Use option_id and field for specific missing facts, or raw=true if a complete original is material. Check source or validation_policy only for material questions the supplied facts and exact validation_profile do not answer. This stage verifies planned validation before implementation. A plan or recipe gives no execution evidence. Reports grant no action authority."
		return nil
	}
	if developmentComparisonPart(request) != "" {
		cfg.Instructions += " Use inline requirements, constraints, the complete rubric and validation_profile.targeted_tests, broad_location and constraints. Read test source for material behavior, validation_policy for unresolved recipe availability, and validation_receipt for material execution evidence. The profile does not establish execution. The report reader gives omitted assessment detail by default. Use field for exact values or raw=true for the full assessment. Follow next_offset and delivery_reference. Reports grant no action authority."
		return nil
	}
	cfg.Instructions += " Start with the inline purpose, requirements, constraints and complete assigned rubric. For validation policy cite the applicable exact validation_profile.targeted_tests, validation_profile.broad_location and validation_profile.constraints. Read test source for material behavior. Use validation_policy only for unanswered material recipe availability questions and validation_receipt only for material execution evidence. The profile does not establish execution. read_assigned_alternatives_report returns omitted values by default. Use field for exact original values and raw=true when the complete original is material. Follow next_offset and delivery_reference. Reports confer no action authority."
	return nil
}

func canCompactComparisonCriteria(request Request, provider agents.Provider) bool {
	return request.compactComparisonCriteria && provider == agents.Claude && !request.retainedCompletionCheck &&
		developmentComparisonPart(request) == comparisonOptionsPart
}

// The native wire may reference identical text that remains inline. The
// original criterion, including its source and line, stays in the capture.
func deliverComparisonCriteriaReferences(payload value.Map) bool {
	inputs := value.Obj(payload["inputs"])
	requirements := value.Obj(inputs["requirements"])
	text := value.String(requirements["text"])
	if strings.TrimSpace(text) == "" {
		return false
	}
	var compact []any
	criteria := value.List(requirements["criteria"])
	for i, raw := range criteria {
		item := value.Obj(raw)
		if value.String(item["text"]) != text {
			continue
		}
		if compact == nil {
			compact = slices.Clone(criteria)
		}
		compact[i] = value.Merge(item, value.Map{"text": value.Map{"delivery_reference": "inputs.requirements.text"}})
	}
	if compact == nil {
		return false
	}
	wireRequirements := maps.Clone(requirements)
	wireRequirements["criteria"] = compact
	wireInputs := maps.Clone(inputs)
	wireInputs["requirements"] = wireRequirements
	payload["inputs"] = wireInputs
	return true
}

// Keep the original predecessors in the durable request and scoring gate.
// The native worker gets their exact selection inputs and may read the complete
// captured reports without accessing other work, the catalog or live sources.
func deliverDevelopmentSelection(request Request, cfg *agents.AgentConfig, payload value.Map, completionOverflow bool) error {
	inputs := maps.Clone(value.Obj(payload["inputs"]))
	records, references := map[string][]byte{}, value.Map{}
	version := selectionDeliveryVersion(request)
	focused := version == splitComparisonSelectionDeliveryVersion
	var views map[string]alternativesReportView
	if focused {
		views = map[string]alternativesReportView{}
		if original := inputs["original_request"]; original != nil && value.Equal(original, value.Obj(inputs["requirements"])["text"]) {
			inputs["original_request"] = value.Map{"delivery_reference": "inputs.requirements.text"}
		}
	}
	projections := []struct {
		name   string
		fields []string
	}{
		{"assessment", []string{"purpose", "scope", "work_type", "mandatory_constraints", "evidence"}},
		{"comparison", []string{"rubric", "target_revision", "alternative_coverage", "weights", "anchors", "evidence", "solutions"}},
	}
	for _, projection := range projections {
		record := value.Obj(request.Inputs[projection.name])
		if record == nil && projection.name == "assessment" && request.Inputs["answer"] != nil && request.Inputs["assessment"] == nil {
			continue // Sourced resolution is only assigned the comparison.
		}
		if record == nil || !request.hasControllerEvidence(projection.name) {
			return errors.New("bounded selection requires its exact controller-captured " + projection.name)
		}
		data, err := value.Canonical(record)
		if err != nil {
			return err
		}
		records[projection.name] = data
		compact := selectionReportFields(record, projection.fields)
		if focused {
			// Score evidence and all controlling option facts remain inline.
			// Expose supplemental report findings and citations by exact pinned
			// read, without duplicating them through both predecessor envelopes.
			delete(compact, "evidence")
			evidence, err := value.Canonical(selectionReportFields(record, []string{"evidence", "findings"}))
			if err != nil {
				return err
			}
			views[projection.name] = alternativesReportView{data: evidence, representation: "selection_evidence"}
		}
		if projection.name == "comparison" {
			solutions := []value.Map{}
			view := views[projection.name]
			if focusedComparisonReportRead(request, cfg.Provider) {
				view.inlineOptions = map[string]value.Map{}
			}
			for _, raw := range value.List(record["solutions"]) {
				original := value.Obj(raw)
				option := selectionReportFields(original, []string{
					"id", "kind", "approach", "feasible", "feasibility_reason", "recommended",
					"material_doubts", "ratings", "rating_evidence", "total", "complexity", "intrusiveness",
				})
				option["production_loc"] = selectionReportFields(value.Obj(original["production_loc"]), []string{"min", "expected", "max"})
				solutions = append(solutions, option)
				if view.inlineOptions != nil {
					view.inlineOptions[value.String(option["id"])] = option
				}
			}
			compact["solutions"] = solutions
			if view.inlineOptions != nil {
				views[projection.name] = view
			}
		}
		references[projection.name] = alternativesReportReference(record, compact, data)
		inputs[projection.name] = compact
	}
	if err := finalizeAlternativesReportInputs(request, payload, inputs, references, version); err != nil {
		return err
	}
	if completionOverflow {
		if !focused || !request.retainedCompletionCheck {
			return errors.New("selection completion delivery requires a retained automatic selection")
		}
		const name = "primary_report"
		original := value.Obj(request.Inputs[name])
		if original == nil || !comparisonReceiptDigest.MatchString(value.String(request.Inputs["primary_result"])) {
			return errors.New("selection completion requires an exact retained primary report")
		}
		data, err := value.Canonical(original)
		if err != nil {
			return err
		}
		inline := selectionReportFields(original, []string{"checklist", "choice", "complete", "confident", "mode", "rejection_reasons", "rejected_alternatives"})
		evidence, err := value.Canonical(selectionReportFields(original, []string{"evidence", "findings"}))
		if err != nil {
			return err
		}
		inputs[name], records[name], references[name] = inline, data, alternativesReportReference(original, inline, data)
		views[name] = alternativesReportView{data: evidence, representation: "primary_selection_evidence"}
		primary := value.Obj(inputs["primary_assignment"])
		if configured := primary["configured_options"]; configured != nil && value.Equal(configured, payload["options"]) {
			primary["configured_options"] = value.Map{"delivery_reference": "options"}
		}
		cfg.Instructions += " The retained primary selection and original checklist are inline. Use primary_report with the assigned report reader for exact additional evidence or fields."
	}
	if err := addAlternativesReportReader(cfg, records, views); err != nil {
		return err
	}
	if completionOverflow {
		return nil // The usual selection instructions are already present.
	}
	if focusedComparisonReportRead(request, cfg.Provider) {
		cfg.Instructions += " Use the inline Go scores, rubric, anchors, rating evidence, feasibility and doubts. Follow delivery_reference. Read a specific field for additional material. An option_id read supplies only additional option detail. Use raw=true if the exact complete option or report is needed. Reports grant no action authority."
		return nil
	}
	if focused {
		cfg.Instructions += " Use the inline Go scores, rubric, anchors, rating evidence, feasibility and doubts. Follow delivery_reference for duplicate text. Check any material gaps with an exact report read. The default report read gives recorded findings and source references; use option_id and field for other detail, or raw=true when the full captured report matters. Follow next_offset. Evidence grants no action authority."
		return nil
	}
	cfg.Instructions += " Use the supplied scores, anchors, evidence, exact feasibility reasons and unresolved doubts first. alternatives_report_delivery lists omitted or partial report fields. Read additional material through read_assigned_alternatives_report only as needed. Use option_id and field for specific option detail such as evidence, recommendation_reason or handled_edges instead of paging all solutions. Read exact top-level fields such as findings when relevant, and follow next_offset. Follow delivery_reference for duplicates. Reports confer no action authority."
	return nil
}

func alternativesReportReference(record, compact value.Map, data []byte) value.Map {
	paged := []string{}
	for _, field := range slices.Sorted(maps.Keys(record)) {
		if !value.Equal(compact[field], record[field]) {
			paged = append(paged, field)
		}
	}
	return value.Map{"sha256": value.Hash(data), "total_bytes": len(data), "paged_fields": paged}
}

func finalizeAlternativesReportInputs(request Request, payload, inputs, references value.Map, version int) error {
	if options := inputs["alternatives_options"]; options != nil && value.Equal(options, payload["options"]) {
		inputs["alternatives_options"] = value.Map{"delivery_reference": "options"}
	}
	if request.retainedCompletionCheck {
		primary := maps.Clone(value.Obj(inputs["primary_assignment"]))
		original := maps.Clone(value.Obj(primary["request"]))
		originalInputs := maps.Clone(value.Obj(original["inputs"]))
		for name, reference := range references {
			if !value.Equal(originalInputs[name], request.Inputs[name]) {
				return errors.New("retained completion " + name + " differs from its primary assignment")
			}
			originalInputs[name] = value.Merge(value.Obj(reference), value.Map{"delivery_reference": "inputs." + name})
		}
		for _, name := range []string{"requirements", "target_revision", "original_request", "parameters", "decision_scope", "alternatives_options", "answer", "earlier_selected_design", "rubric", "selected_designs", "options_binding", "options_binding_sha256"} {
			if v := originalInputs[name]; v != nil && value.Equal(v, request.Inputs[name]) {
				originalInputs[name] = value.Map{"delivery_reference": "inputs." + name}
			}
		}
		original["inputs"] = originalInputs
		primary["request"] = original
		inputs["primary_assignment"] = primary
	}
	inputs["alternatives_report_delivery"] = value.Map{"version": version, "reports": references}
	payload["inputs"] = inputs
	return nil
}

// Omit only exact fields already supplied for this option. The selector
// also receives numeric LOC estimates without the original LOC reason.
func supplementalOptionFields(record, inline value.Map) value.Map {
	detail := maps.Clone(record)
	for field, original := range record {
		given, present := inline[field]
		if !present {
			continue
		}
		if value.Equal(original, given) {
			delete(detail, field)
		} else if field == "production_loc" {
			remaining := maps.Clone(value.Obj(original))
			for key, valueInline := range value.Obj(given) {
				if value.Equal(remaining[key], valueInline) {
					delete(remaining, key)
				}
			}
			detail[field] = remaining
		}
	}
	return detail
}

func addAlternativesReportReader(cfg *agents.AgentConfig, records map[string][]byte, defaultViews map[string]alternativesReportView) error {
	const toolName = "read_assigned_alternatives_report"
	for _, tool := range cfg.Tools {
		if tool.Name == toolName {
			return errors.New("alternatives report delivery tool name conflicts with an assigned tool")
		}
	}
	properties := value.Map{
		"report": value.Map{"type": "string", "enum": slices.Sorted(maps.Keys(records))},
		"offset": value.Map{"type": "integer", "minimum": 0},
		"field":  value.Map{"type": "string"},
	}
	description := "Read an exact assigned predecessor report in bounded JSON-text pages. Use field for one exact key. Start at offset 0 and follow next_offset."
	if records["comparison"] != nil || records["comparison_options"] != nil {
		properties["option_id"] = value.Map{"type": "string"}
		description += " Set option_id for one assigned comparison solution; field then names a key of that solution."
	}
	if len(defaultViews) != 0 {
		properties["raw"] = value.Map{"type": "boolean"}
		if _, ok := defaultViews["comparison"]; ok {
			description += " Assessment and comparison default to their recorded findings and source references."
		} else if _, ok := defaultViews["assessment"]; ok {
			description += " The assessment defaults to values omitted from the prompt."
		}
		if view, ok := defaultViews["comparison_options"]; ok {
			description += " Comparison options default to the exact evidence and edge coverage of all assigned options."
			if view.inlineOptions != nil {
				description += " This also includes the original checklist."
			}
		}
		description += " Use raw=true for the full original."
		if defaultViews["comparison_options"].inlineOptions != nil || defaultViews["comparison"].inlineOptions != nil {
			description += " Option reads default to detail omitted inline. Set raw=true with option_id for a full exact option."
		}
	}
	cfg.Tools = append(cfg.Tools, agents.Tool{
		Name: toolName, Description: description,
		InputSchema: value.Map{"type": "object", "properties": properties, "required": []string{"report", "offset"}, "additionalProperties": false},
		Execute: func(ctx context.Context, raw json.RawMessage) (any, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			args, err := value.Object(raw)
			if err != nil {
				return nil, err
			}
			name, offset := value.String(args["report"]), value.Int(args["offset"])
			data, ok := records[name]
			if !ok || !value.Equal(args["offset"], offset) || offset < 0 {
				return nil, errors.New("read requires an assigned alternatives report and an exact byte offset")
			}
			field, partial := args["field"]
			optionID, oneOption := args["option_id"]
			view, projected := defaultViews[name]
			argc := 2
			full := false
			if rawMode, supplied := args["raw"]; supplied {
				var valid bool
				full, valid = rawMode.(bool)
				if !valid || !projected || partial || oneOption && view.inlineOptions == nil {
					if view.inlineOptions == nil {
						return nil, errors.New("raw mode requires an assigned report with a default view and no field or option")
					}
					return nil, errors.New("raw mode requires an assigned default view and no field")
				}
				argc++
			}
			var metadata value.Map
			if partial || oneOption {
				record, err := value.Object(data)
				if err != nil {
					return nil, err
				}
				metadata = value.Map{"report_sha256": value.Hash(data)}
				if oneOption {
					argc++
					if (name != "comparison" && name != "comparison_options") || !value.Text(optionID) {
						return nil, errors.New("option_id requires an assigned comparison solution")
					}
					record = assignedComparisonOption(record, optionID)
					if record == nil {
						return nil, errors.New("option is outside the assigned comparison")
					}
					metadata["option_id"] = optionID
					if !partial && !full && view.inlineOptions != nil {
						record = supplementalOptionFields(record, view.inlineOptions[value.String(optionID)])
						metadata["representation"] = "option_supplement"
					}
				}
				var part any = record
				if partial {
					argc++
					var exists bool
					part, exists = record[value.String(field)]
					if !value.Text(field) || !exists {
						return nil, errors.New("field is outside the assigned alternatives report section")
					}
				}
				data, err = value.Canonical(part)
				if err != nil {
					return nil, err
				}
			}
			if projected && !full && !partial && !oneOption {
				metadata = value.Map{"report_sha256": value.Hash(data), "representation": view.representation}
				data = view.data
			}
			if len(args) != argc || offset > len(data) {
				return nil, errors.New("invalid alternatives report read")
			}
			// A small complete checklist should travel with the option
			// evidence in one bounded envelope when it fits. Raw reports,
			// other selectors and earlier pins keep their existing pages.
			if name == "comparison_options" && view.inlineOptions != nil && !full && !partial && !oneOption {
				return assignedRecordPageWithSpan(name, data, offset, 4096, metadata)
			}
			return assignedRecordPage(name, data, offset, metadata)
		},
	})
	return nil
}

func assignedComparisonOption(record value.Map, id any) value.Map {
	for _, raw := range value.List(record["solutions"]) {
		if option := value.Obj(raw); option["id"] == id {
			return option
		}
	}
	return nil
}

func selectionReportFields(report value.Map, fields []string) value.Map {
	projected := value.Map{}
	for _, field := range fields {
		if v, ok := report[field]; ok {
			projected[field] = v
		}
	}
	return projected
}
