package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Develop runs under the existing plugin admission and owner lock. Semantic
// children use the engine's ordinary checkpoints, native receipts, completion
// validation and retained retry/refresh allowances; no new agent loop is added.
// The returned prerequisite is consumed at the implementation boundary below.
func (r *Runtime) Develop(ctx context.Context, request Request, current func(context.Context) (value.Map, error)) (Outcome, error) {
	if r.Engine.Lifecycle == nil || request.Invocation.Skill != config.DevelopSkill {
		return Outcome{}, errors.New("development requires retained Go admission")
	}
	ctx, startErr := r.Engine.integrationRun(ctx)
	if startErr != nil {
		return blockedIntegration(request.ID, startErr), startErr
	}
	if err := r.Engine.pinIntegrationSlot(ctx, request); err != nil {
		return blockedIntegration(request.ID, err), err
	}
	ctx, request, integrationErr := r.Engine.bindIntegrations(ctx, request)
	if integrationErr != nil {
		return blockedIntegration(request.ID, integrationErr), integrationErr
	}
	if plugin.DevelopmentSetupBlocksWork(ctx) {
		original, err := plugin.RetainedDevelopmentAuthority(ctx, r.Locations, request.ID)
		if err != nil {
			return Outcome{}, err
		}
		if !managesReadiness(original) || r.PR != original.LinkedPR {
			return Outcome{}, errors.New("setup-blocked reconciliation requires original readiness authority")
		}
		// Only reconcile pending effects or return an attributable stale PR
		// to draft. A semantic action policy that needs a worker still blocks.
		recovery := *r
		engine := *r.Engine
		engine.Worker = nil
		recovery.Engine = &engine
		_, err = recovery.reconcileReadiness(ctx, request, original)
		out := developmentBlocked(request, "setup", value.Map{"pr": r.PR, "ready": false})
		return out, plugin.DevelopmentIterationStop(ctx, r.Engine.Lifecycle, request.ID, original, err)
	}
	if r.PR != "" {
		original, err := plugin.RetainedDevelopmentAuthority(ctx, r.Locations, request.ID)
		if err != nil {
			return Outcome{}, err
		}
		if outcome, err := r.reconcileReadiness(ctx, request, original); outcome.Complete || err != nil {
			if err != nil && outcome.Report == nil {
				outcome = developmentBlocked(request, "readiness", value.Map{"pr": r.PR, "ready": false})
			}
			return outcome, plugin.DevelopmentIterationStop(ctx, r.Engine.Lifecycle, request.ID, original, err)
		}
	}
	requirements, err := current(ctx)
	if err != nil {
		return Outcome{}, err
	}
	target := value.MustDigest(requirements)
	r.Engine.DevelopmentGate = func(ctx context.Context, _ Request) error {
		fresh, err := current(ctx)
		if err != nil {
			return err
		}
		if err = r.RequireDevelopmentAlternatives(ctx, request.ID, value.MustDigest(fresh)); err != nil {
			return err
		}
		proof, err := r.developmentProof(ctx)
		if err != nil {
			return err
		}
		return r.verifyDevelopmentGoverning(ctx, proof, request.Validation)
	}
	consumed := map[string]value.Map{}
	beforeLeaf := r.Engine.BeforeLeaf
	r.Engine.BeforeLeaf = func(ctx context.Context, child Request) (Request, error) {
		var err error
		if beforeLeaf != nil {
			child, err = beforeLeaf(ctx, child)
		}
		if err != nil {
			return child, err
		}
		if strings.HasPrefix(child.ID, request.ID+"/issue-alternatives/") {
			// SDK workers consume setup even without a Runtime leaf hook.
			child, err = r.RefreshSetupContext(ctx, child)
			if err != nil {
				return child, err
			}
			consumed[child.ID] = value.Map{"setup": value.MustDigest(child.Inputs["repository_setup"]), "decisions": value.MustDigest(child.Inputs["repository_decisions"]), "binding": child.Binding}
			if child.decisionQuery != nil {
				consumed[child.ID]["decision_query"] = child.decisionQuery
			}
		}
		return child, nil
	}
	defer func() { r.Engine.BeforeLeaf = beforeLeaf }()
	r.Engine.lifecycleRetryLimit = 1
	settings, controls, err := r.developmentControls(request.Invocation.Agent)
	if err != nil {
		return Outcome{}, err
	}
	prior, err := r.developmentProof(ctx)
	if err != nil {
		return Outcome{}, err
	}
	if prior == nil && r.PR != "" {
		original, err := plugin.RetainedDevelopment(r.Locations, request.ID)
		if err != nil {
			return Outcome{}, err
		}
		if original.LinkedPR != "" {
			// Reassessment can replace retained original evidence; a linked PR
			// cannot create missing original authority through a semantic leaf.
			_, err := r.DevelopmentAlternatives(ctx)
			if err == nil {
				err = errors.New("linked development has no verified issue alternatives")
			}
			return developmentBlocked(request, "assessment", nil), err
		}
	}
	// Verify the immutable original outcomes before using any prior choice as
	// continuity authority, even when current rows are mid-refresh.
	governingInputs := value.Map{"invocation": request.Invocation, "validation": request.ValidationProfile, "policies": request.DecisionPolicies, "binding": request.Binding}
	decisionScope, explicitDecisionScope := request.Inputs["decision_scope"]
	if explicitDecisionScope {
		governingInputs["decision_scope"] = decisionScope
	}
	governing := value.MustDigest(value.Merge(controls, governingInputs))

	if prior != nil && prior["requirements"] == target && prior["implementation_governing"] == governing && r.Effects != nil {
		if r.verifyDevelopmentGoverning(ctx, prior, request.Validation) == nil {
			if err = r.verifyDevelopmentProof(ctx, prior, request.ID, target, true); err != nil {
				return Outcome{}, err
			}
			return r.implementDevelopment(ctx, request, requirements, prior, current)
		}
		// Governing changes reenter ordinary checkpoint freshness/refresh admission.
		// No new identities, budgets or automatic cycles are manufactured here.
	}
	priorDesigns := map[string]string{}
	priorQuestions := map[string]alternatives.SelectionQuestion{}
	if prior != nil {
		if err = r.verifyDevelopmentProof(ctx, prior, request.ID, value.String(prior["requirements"]), false); err != nil {
			return Outcome{}, err
		}
		for scope, raw := range value.Obj(prior["choices"]) {
			compared, err := r.developmentComparison(prior, scope)
			if err != nil {
				return Outcome{}, err
			}
			fingerprint, err := developmentApproach(compared, value.String(raw))
			if err != nil {
				return Outcome{}, err
			}
			priorDesigns[scope] = fingerprint
		}
		err = r.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
			for scope, raw := range value.Obj(prior["sources"]) {
				var q alternatives.SelectionQuestion
				if err := policies.Decode(value.Obj(m["go_issue_alternatives_questions"])[value.String(value.Obj(raw)["question"])], &q); err != nil {
					return err
				}
				priorQuestions[scope] = q
			}
			return nil
		})
		if err != nil {
			return Outcome{}, err
		}
	}
	version, err := r.developmentProofVersion(ctx, request, prior)
	if err != nil {
		return Outcome{}, err
	}
	pageEarlierDesign, err := r.earlierDesignDelivery(ctx, version)
	if err != nil {
		return Outcome{}, err
	}
	proof := value.Map{"version": version, "request": request.ID, "requirements": target, "stages": value.Map{}, "choices": value.Map{}, "sources": value.Map{}, "question_previous": value.Map{}}
	var optionChecklist string
	var compactAssessment bool
	var compactCriteria bool
	var focusedDecisionRead int
	var focusedReportRead, focusedEvidenceReadGuide bool
	if version == comparisonPartsVersion {
		proof["comparison_settings_sha256"] = value.MustDigest(settings.Options)
		if err := r.Engine.Lifecycle.InspectPolicies(ctx, func(control value.Map) error {
			assessment := control[developmentAssessmentControl]
			if assessment != nil && assessment != tasks.StructuredDevelopmentAssessmentVersion ||
				prior != nil && !value.Equal(prior["assessment_output_contract"], assessment) {
				return errors.New("retained managed development assessment changed")
			}
			if assessment != nil {
				proof["assessment_output_contract"] = assessment
			}
			if prompt, present := control[developmentAssessmentPromptControl]; present {
				if assessment == nil || !value.Equal(prompt, developmentAssessmentCompactPrompt) {
					return errors.New("retained managed development assessment prompt changed")
				}
				compactAssessment = true
			}
			mode, present := control[comparisonChecklistControl]
			if (present && !validComparisonChecklistMode(mode)) || (prior != nil && prior["comparison_checklist"] != mode) {
				return errors.New("retained managed comparison checklist changed")
			}
			if present {
				optionChecklist = value.String(mode)
				proof["comparison_checklist"] = mode
			}
			if pin, present := control[comparisonCriteriaDeliveryControl]; present {
				if !value.Equal(pin, comparisonCriteriaDeliveryVersion) {
					return errors.New("retained managed comparison criteria delivery changed")
				}
				compactCriteria = true
			}
			if pin, present := control[comparisonDecisionReadControl]; present {
				if !validComparisonDecisionReadVersion(pin) {
					return errors.New("retained managed comparison decision read changed")
				}
				focusedDecisionRead = value.Int(pin)
			}
			if pin, present := control[comparisonReportReadControl]; present {
				if !validComparisonReportReadVersion(pin) {
					return errors.New("retained managed comparison report read changed")
				}
				focusedReportRead = true
				focusedEvidenceReadGuide = value.Equal(pin, comparisonEvidenceReadGuideVersion)
			}
			return nil
		}); err != nil {
			return Outcome{}, err
		}
	}
	selectionPolicy := value.Obj(settings.Options["selection"])
	proof["implementation_governing"] = governing
	proof["implementation_controls"] = value.Map{"version": 1, "agent": value.Clone(request.Invocation.Agent), "fingerprint": value.MustDigest(controls)}
	proof["selection_policy"] = value.Map{"mode": selectionPolicy["mode"], "enabled": selectionPolicy["enabled"], "min_score_gap": selectionPolicy["min_score_gap"]}
	inputs := value.Map{"requirements": requirements, "target_revision": target, "original_request": request.Invocation.Instructions, "parameters": request.Inputs, "alternatives_options": settings.Options}
	if explicitDecisionScope {
		inputs["decision_scope"] = decisionScope
	}
	// Options/instructions/agent controls are part of governing identity. Live
	// requirement bytes and predecessor evidence are captured consumed inputs.
	stage := func(name, instruction string, data value.Map, validate func(value.Map) error) (Outcome, error) {
		if err := r.verifyDevelopmentControls(proof); err != nil {
			return Outcome{}, err
		}
		fresh, err := current(ctx)
		if err != nil || value.MustDigest(fresh) != target {
			return Outcome{}, errors.Join(err, errors.New("requirements changed before alternatives stage; needs-refresh"))
		}
		id := request.ID + "/issue-alternatives/" + name
		behavior, _, _ := strings.Cut(name, "-")
		if behavior == "resolution" {
			behavior = "selection"
		}
		call, err := r.Engine.Config.Configured(config.Invocation{Skill: "dk-workflows:dk-issue-alternatives", Instructions: instruction, Agent: request.Invocation.Agent, Required: true}, r.developmentRepository(), r.Engine.Upstream)
		if err != nil {
			return Outcome{}, err
		}
		child := Request{originalComparison: true, ID: id, Invocation: call, Role: "reviewer", BehaviorRole: behavior, Inputs: value.Merge(inputs, data), Validation: request.Validation, ValidationProfile: request.ValidationProfile, DecisionPolicies: request.DecisionPolicies, Checklist: tasks.CompletionChecklist(), Validate: validate, policyRoot: request.ID, policyOrigins: []string{request.ID, id}}
		if behavior == "assessment" {
			child.structuredAssessment = proof["assessment_output_contract"] == tasks.StructuredDevelopmentAssessmentVersion
			child.compactAssessment = compactAssessment
		}
		if behavior == "comparison" {
			child = child.withControllerEvidence("assessment", data["assessment"])
			child.focusedDecisionRead = focusedDecisionRead
			if strings.HasPrefix(name, comparisonEvidencePart+"-") {
				child.comparisonPart = comparisonEvidencePart
				child.focusedReportRead = focusedReportRead
				child.focusedEvidenceReadGuide = focusedEvidenceReadGuide
				child = child.withControllerEvidence("comparison_options", data["comparison_options"]).
					withControllerEvidence("options_binding", data["options_binding"])
			} else if version == comparisonPartsVersion {
				child.comparisonPart = comparisonOptionsPart
				child.optionChecklist = optionChecklist
				child.compactComparisonCriteria = compactCriteria
				if previous := data["earlier_selected_design"]; pageEarlierDesign && previous != nil {
					child.pageEarlierDesign = true
					child = child.withControllerEvidence("earlier_selected_design", previous)
				}
			}
		}
		if behavior == "selection" {
			child.splitComparisonSelection = version == comparisonPartsVersion && strings.HasPrefix(name, "selection-")
			if child.splitComparisonSelection {
				child.focusedDecisionRead = focusedDecisionRead
				child.focusedReportRead = focusedReportRead
			}
			for _, name := range []string{"assessment", "comparison"} {
				if predecessor, ok := data[name]; ok {
					child = child.withControllerEvidence(name, predecessor)
				}
			}
		}
		out, err := r.Engine.execute(ctx, child, []string{config.DevelopSkill})
		if err != nil || !outcomeSatisfied(out) {
			return out, errors.Join(err, fmt.Errorf("required issue-alternatives %s is unfinished", name))
		}
		fresh, err = current(ctx)
		if err != nil || value.MustDigest(fresh) != target {
			return out, errors.Join(err, errors.New("requirements changed during alternatives stage; needs-refresh"))
		}
		if err = validate(out.Report); err != nil {
			return out, err
		}
		if err = tasks.ValidateChecklistReport(tasks.CompletionChecklist(), out.Report); err != nil {
			return out, err
		}
		var ref value.Map
		err = r.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
			row := value.Obj(value.Obj(m["tasks"])[id])
			if row["state"] != "succeeded" || row["result"] == nil {
				return errors.New("missing terminal alternatives checkpoint")
			}
			ref = value.Map{"task": id, "result": row["result"], "report": value.MustDigest(out.Report), "governing": consumed[id]}
			return nil
		})
		if err == nil {
			err = r.verifyDevelopmentStageGoverning(ctx, ref, request.Validation)
		}
		if err == nil {
			value.Obj(proof["stages"])[name] = ref
		}
		return out, err
	}
	assessmentContract := proof["assessment_output_contract"]
	assessmentInstruction := "Assess the complete issue purpose and requirements before implementation. Use the supplied assessment_prompt and scoring guidance. Return purpose, scope, rationale, work_type, mandatory_constraints and scoped rubrics with positive weights totaling 100 and 0/50/100 anchors, evidence and the required completion checklist. Do no implementation or external mutations."
	if assessmentContract != nil {
		assessmentInstruction = structuredAssessmentInstruction
	}
	if serviceIssue(ctx) {
		assessmentInstruction += investigationInstructions
	}
	assessment, err := stage("assessment", assessmentInstruction, nil, func(report value.Map) error {
		if serviceIssue(ctx) {
			if _, err := issueInvestigation(report); err != nil {
				return err
			}
		}
		_, err := developmentAssessmentReport(report, assessmentContract)
		return err
	})
	if err != nil {
		return developmentBlocked(request, "assessment", nil), err
	}
	assessed, err := claimedDevelopmentAssessment(assessment, assessmentContract)
	if err != nil {
		return developmentBlocked(request, "assessment", nil), err
	}
	if serviceIssue(ctx) {
		investigation, err := issueInvestigation(assessment.Report)
		if err != nil {
			return developmentBlocked(request, "investigation", nil), err
		}
		if len(value.List(investigation["questions"])) > 0 {
			return developmentBlocked(request, "product-decision", value.Map{"questions": investigation["questions"], "reason": "operator decision required before selecting a design"}), nil
		}
		inputs["investigation"] = investigation
	}
	rubrics := value.List(assessed["rubrics"])
	var earlierDesign value.Map
	for n, raw := range rubrics {
		rubric := value.Obj(raw)
		rubricID := value.String(rubric["id"])
		name := fmt.Sprintf("comparison-%d", n)
		var compared value.Map
		comparisonInputs := value.Map{"assessment": assessed, "rubric": rubricID}
		if earlierDesign != nil {
			comparisonInputs["earlier_selected_design"] = earlierDesign
		}
		instruction := "Compare materially distinct whole-problem approaches against the supplied accepted assessment and this scoped rubric. Include the smallest viable approach and alternatives; cover the complete requirements and mandatory constraints, supported feasibility, edges, production LOC bounds, complexity, intrusiveness, all anchored ratings/evidence and reasonable alternative coverage. Bind rubric and target_revision exactly. Return evidence and the completion checklist; do not implement or select without supplied authority."
		if version == comparisonPartsVersion {
			instruction = "Compare all whole-problem options together using the assigned rubric. Record each required phase, material option facts and proof, and coverage. Complete the checklist for option analysis. Do not implement or select."
		}
		comparison, err := stage(name, instruction, comparisonInputs, func(report value.Map) error {
			if optionChecklist != "" {
				if err := validateComparisonChecklistReferences(report, optionChecklist); err != nil {
					return err
				}
			}
			_, err := alternatives.AssessedComparison(report, assessed, rubricID, target, false)
			return err
		})
		if err != nil {
			return developmentBlocked(request, name, nil), err
		}
		var verification Outcome
		if version == comparisonPartsVersion {
			binding, bindErr := comparisonEvidenceBinding(comparison, assessment.Report, assessed, value.String(proof["comparison_settings_sha256"]))
			if bindErr != nil {
				return developmentBlocked(request, name, nil), bindErr
			}
			name = comparisonPartName(comparisonEvidencePart, n)
			data := value.Map{"assessment": assessed, "rubric": rubricID, "comparison_options": comparison.Report,
				"options_binding": binding, "options_binding_sha256": value.MustDigest(binding)}
			verification, err = stage(name, "Independently verify the evidence and whole-problem coverage of the exact retained option comparison before selection. Report supporting evidence, material findings and the completion checklist. Do not edit source, score again or restate options. Do not mark complete if an option has a material unsupported assessment or the comparison is incomplete.", data, func(report value.Map) error {
				return verifyComparisonEvidence(report, binding, rubricID, target)
			})
			if err != nil {
				return developmentBlocked(request, name, nil), err
			}
		}
		// Recompute after execution/reuse; worker-supplied totals never govern.
		compared, err = scopedDevelopmentComparison(proof, assessment, rubricID, comparison, verification)
		if err != nil {
			return Outcome{}, err
		}
		policy := value.Obj(settings.Options["selection"])
		old := value.String(value.Obj(prior["choices"])[rubricID])
		if old == "" && len(priorDesigns) > 0 {
			// A renamed rubric cannot discard the settled whole-problem design.
			keys := make([]string, 0, len(priorDesigns))
			for key := range priorDesigns {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			old = value.String(value.Obj(prior["choices"])[keys[0]])
		}
		var choice any
		selectionCheck := func(report value.Map) error {
			if err := alternatives.Evidence(report); err != nil {
				return err
			}
			// Models cannot manufacture a sourced user answer. The resolution
			// assignment below is the only manual-selection path.
			if report["mode"] != "auto" {
				return errors.New("selection requires Go-supplied sourced authority for manual choices")
			}
			var e error
			choice, e = alternatives.AssessedSelection(compared, policy, report)
			if e != nil {
				return e
			}
			if !value.Equal(choice, report["choice"]) {
				return errors.New("selection disagrees with Go scoring")
			}
			return selectionReasons(report, compared, choice)
		}
		selected, err := stage(fmt.Sprintf("selection-%d", n), "Assess selection confidence, sensitivity and material doubts using supplied selection policy and Go-calculated comparison. Use mode auto; if policy or evidence cannot settle selection return choice null, never invent a human source. A settled choice needs a reason and rejection_reasons for every other option. Return evidence and completion checklist.", value.Map{"assessment": assessed, "comparison": compared}, selectionCheck)
		if err != nil {
			return developmentBlocked(request, "selection", nil), err
		}
		if err = selectionCheck(selected.Report); err != nil {
			return Outcome{}, err
		}
		continuous := len(priorDesigns) == 0
		if choice != nil && len(priorDesigns) > 0 {
			fingerprint, err := developmentApproach(compared, value.String(choice))
			if err != nil {
				return Outcome{}, err
			}
			if previous, sameScope := priorDesigns[rubricID]; sameScope {
				continuous = previous == fingerprint
			} else {
				continuous = true
				for _, previous := range priorDesigns {
					continuous = continuous && previous == fingerprint
				}
			}
		}
		previous, previousProof := old, ""
		if prior != nil {
			previousProof = value.MustDigest(prior)
		}
		applicable := false
		if q, ok := priorQuestions[rubricID]; ok && alternatives.VerifySelectionAuthority(q, request.ID+"/issue-alternatives/"+rubricID, target, compared, q.Previous, q.PreviousProof) == nil {
			// Reuse the original human authority with its original prior binding.
			previous, previousProof, applicable = q.Previous, q.PreviousProof, true
		}
		if choice == nil || !continuous || applicable {
			if policy["mode"] == "automatic" {
				return developmentBlocked(request, "selection", value.Map{"reason": "automatic selection is unresolved; no permission or new choice is inferred"}), nil
			}
			value.Obj(proof["question_previous"])[rubricID] = previous
			q, err := alternatives.SelectionAnswer(ctx, r.Engine.Lifecycle, request.ID+"/issue-alternatives/"+rubricID, target, compared, previous, previousProof)
			if err != nil {
				return Outcome{}, err
			}
			if q.Answer == nil {
				return developmentBlocked(request, "selection", value.Map{"question": q, "reason": "explicit sourced approach choice required; affected implementation is paused"}), nil
			}
			answer := value.Map{"choice": q.Answer.Interpretation, "user_source": q.Answer.Source}
			_, err = stage(fmt.Sprintf("resolution-%d", n), "Apply only the supplied explicit scoped human answer to the evaluated feasible option. Return mode manual, its exact choice and user_source (also in evidence), reason and rejection_reasons for every other option, plus the completion checklist. The answer grants no editing/publication permission.", value.Map{"comparison": compared, "answer": answer}, func(report value.Map) error {
				if report["mode"] != "manual" || report["choice"] != answer["choice"] || report["user_source"] != answer["user_source"] {
					return errors.New("manual selection differs from sourced answer")
				}
				found := false
				for _, ref := range value.List(report["evidence"]) {
					found = found || ref == answer["user_source"]
				}
				if !found {
					return errors.New("manual selection omitted original answer source")
				}
				var e error
				choice, e = alternatives.AssessedSelection(compared, value.Merge(policy, value.Map{"mode": "semi-manual"}), report)
				if e != nil {
					return e
				}
				return selectionReasons(report, compared, choice)
			})
			if err != nil {
				return developmentBlocked(request, "selection", nil), err
			}
			value.Obj(proof["sources"])[rubricID] = value.Map{"question": q.ID, "governing": q.Governing, "source": q.Answer.Source}
		}
		value.Obj(proof["choices"])[rubricID] = choice
		if n == 0 && len(rubrics) > 1 {
			id := value.String(choice)
			design, err := developmentMaterialDesign(compared, id)
			if err != nil {
				return developmentBlocked(request, "selection", nil), err
			}
			earlierDesign = value.Map{"rubric": rubricID, "option_id": id, "design": design}
		}
	}
	// Every scope describes the same whole-problem design. Compare material
	// content across scoped winners; local option IDs have no cross-report identity.
	if err = r.verifyDevelopmentDesigns(proof); err != nil {
		return developmentBlocked(request, "selection", value.Map{"reason": err.Error()}), nil
	}
	fresh, err := current(ctx)
	if err != nil || value.MustDigest(fresh) != target {
		return developmentBlocked(request, "requirements", nil), errors.Join(err, errors.New("requirements changed during alternatives; needs-refresh"))
	}
	if err = r.verifyDevelopmentGoverning(ctx, proof, request.Validation); err != nil {
		return Outcome{}, err
	}
	if err = r.retainDevelopmentProof(ctx, proof); err != nil {
		return Outcome{}, err
	}
	// This is the actual downstream boundary. Future edit/draft controllers must
	// consume this verified proof; their absence is a separate truthful blocker.
	if err = r.RequireDevelopmentAlternatives(ctx, request.ID, target); err != nil {
		return Outcome{}, err
	}
	return r.implementDevelopment(ctx, request, requirements, proof, current)
}

func selectionReasons(report, compared value.Map, choice any) error {
	if choice == nil {
		return nil
	}
	if !value.Text(report["reason"]) || len(value.Obj(report["rejection_reasons"])) != len(value.List(compared["solutions"]))-1 {
		return errors.New("settled selection requires reason and every rejection rationale")
	}
	for _, raw := range value.List(compared["solutions"]) {
		m := value.Obj(raw)
		if m["id"] != choice && !value.Text(value.Obj(report["rejection_reasons"])[value.String(m["id"])]) {
			return errors.New("missing rejected alternative rationale")
		}
	}
	return nil
}

func developmentBlocked(request Request, stage string, extra value.Map) Outcome {
	return Outcome{ID: request.ID, State: "blocked", Report: value.Merge(value.Map{"complete": false, "workflow_state": "blocked", "request_id": request.ID, "prerequisite": stage}, extra)}
}

// developmentState distinguishes first use from damaged retained authority.
// The same reader runs inside the retention lock, including after a prior read.
func developmentState(m value.Map) (value.Map, value.Map, error) {
	if err := alternatives.ValidateSelectionQuestions(m); err != nil {
		return nil, nil, err
	}
	raw, present := m["go_issue_alternatives"]
	if !present {
		return nil, nil, nil
	}
	state := value.Obj(raw)
	if state == nil || len(state) != 2 {
		return nil, nil, errors.New("damaged alternatives state; preserve original evidence")
	}
	history := value.Obj(state["history"])
	if history == nil {
		return nil, nil, errors.New("damaged alternatives history; preserve original evidence")
	}
	for hash, raw := range history {
		proof := value.Obj(raw)
		if proof == nil || !validDevelopmentProofVersion(proof) || value.MustDigest(proof) != hash ||
			!value.Text(proof["request"]) || !value.Text(proof["requirements"]) || len(value.Obj(proof["stages"])) == 0 || len(value.Obj(proof["choices"])) == 0 ||
			value.Obj(proof["sources"]) == nil || value.Obj(proof["question_previous"]) == nil || value.Obj(proof["selection_policy"]) == nil {
			return nil, nil, errors.New("damaged or newer alternatives history; preserve original evidence")
		}
	}
	proof := value.Obj(history[value.String(state["current"])])
	if proof == nil || value.MustDigest(proof) != state["current"] {
		return nil, nil, errors.New("damaged original alternatives proof; preserve original evidence")
	}
	return state, proof, nil
}
func (r *Runtime) developmentProof(ctx context.Context) (value.Map, error) {
	var proof value.Map
	err := r.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
		var err error
		_, proof, err = developmentState(m)
		return err
	})
	return proof, err
}
func (r *Runtime) retainDevelopmentProof(ctx context.Context, proof value.Map) error {
	return r.Engine.Lifecycle.PolicyControl(ctx, func(m value.Map) error {
		state, _, err := developmentState(m)
		if err != nil {
			return err
		}
		if state == nil {
			state = value.Map{"history": value.Map{}}
		}
		history := value.Obj(state["history"])
		hash := value.MustDigest(proof)
		history[hash] = proof
		state["current"] = hash
		m["go_issue_alternatives"] = state
		return nil
	})
}

// RequireDevelopmentAlternatives is also enforced by the engine on enabled
// implementation leaves in this development tree, including direct bypasses.
func (r *Runtime) RequireDevelopmentAlternatives(ctx context.Context, id, requirements string) error {
	proof, err := r.developmentProof(ctx)
	if err != nil {
		return err
	}
	return r.verifyDevelopmentProof(ctx, proof, id, requirements, true)
}

func (r *Runtime) verifyDevelopmentProof(ctx context.Context, proof value.Map, id, requirements string, current bool) error {
	if proof["request"] != id || proof["requirements"] != requirements || len(value.Obj(proof["choices"])) == 0 {
		return errors.New("implementation requires current verified issue alternatives")
	}
	reports := map[string]Outcome{}
	var uses []integrationUse
	questions := value.Map{}
	history := value.Map{}
	err := r.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
		if m["state"] == "canceled" {
			return errors.New("whole-workflow stop prevents alternatives release")
		}
		questions = value.Obj(m["go_issue_alternatives_questions"])
		history = value.Obj(value.Obj(m["go_issue_alternatives"])["history"])
		for name, raw := range value.Obj(proof["stages"]) {
			ref := value.Obj(raw)
			row := value.Obj(value.Obj(m["tasks"])[value.String(ref["task"])])
			if current && (row["state"] != "succeeded" || !value.Equal(row["result"], ref["result"])) {
				return errors.New("alternatives terminal evidence changed")
			}
			original, err := r.Engine.Lifecycle.Outcome(value.Map{"result": ref["result"]})
			if err != nil {
				return err
			}
			var out Outcome
			if err = decodeOutcome(original, &out); err != nil {
				return err
			}
			if !outcomeSatisfied(out) || value.MustDigest(out.Report) != ref["report"] {
				return errors.New("invalid alternatives original outcome")
			}
			if err = tasks.ValidateChecklistReport(tasks.CompletionChecklist(), out.Report); err != nil {
				return err
			}
			if out.NativeEvidence == nil {
				return errors.New("alternatives require original native terminal receipts")
			}
			output, err := tasks.ValidateNativeReceiptOutput(ctx, r.Locations, out.ID, out.NativeEvidence)
			if err != nil {
				return err
			}
			parsed, err := DecodeReport(string(output))
			if err != nil || !value.Equal(parsed, out.Report) {
				return errors.New("alternatives original differs from native semantic evidence")
			}
			if value.Equal(proof["version"], comparisonPartsVersion) && strings.HasPrefix(name, "comparison-") &&
				(out.ID != id+"/issue-alternatives/"+name || out.ID != ref["task"]) {
				return errors.New("comparison proof has a foreign native assignment")
			}
			if name == "assessment" && proof["assessment_output_contract"] != nil &&
				(out.ID != id+"/issue-alternatives/assessment" || out.ID != ref["task"]) {
				return errors.New("assessment proof has a foreign native assignment")
			}
			reports[name] = out
			uses = mergeIntegrationUses(uses, out.Integrations)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if current {
		if err = checkIntegrationProofs(ctx, r.Engine.Integrations, uses); err != nil {
			return err
		}
	}
	assessment, err := claimedDevelopmentAssessment(reports["assessment"], proof["assessment_output_contract"])
	if err != nil {
		return err
	}
	if serviceIssue(ctx) {
		investigation, err := issueInvestigation(reports["assessment"].Report)
		if err != nil || len(value.List(investigation["questions"])) != 0 {
			return errors.New("verified investigation with settled product decisions required")
		}
	}
	if len(value.Obj(proof["choices"])) != len(value.List(assessment["rubrics"])) {
		return errors.New("alternatives proof omits scoped choices")
	}
	for i, raw := range value.List(assessment["rubrics"]) {
		rubric := value.String(value.Obj(raw)["id"])
		primary, verification := comparisonProofNames(proof, i)
		compared, err := scopedDevelopmentComparison(proof, reports["assessment"], rubric, reports[primary], reports[verification])
		if err != nil {
			return err
		}
		selected := reports[fmt.Sprintf("selection-%d", i)].Report
		policy := value.Obj(proof["selection_policy"])
		if source := value.Obj(value.Obj(proof["sources"])[rubric]); source != nil {
			var q alternatives.SelectionQuestion
			if err = policies.Decode(questions[value.String(source["question"])], &q); err != nil {
				return err
			}
			if q.Answer == nil || q.Requirements != requirements || q.Governing != source["governing"] || q.Answer.Source != source["source"] {
				return errors.New("alternatives selection lost original human authority")
			}
			if err = alternatives.VerifySelectionAuthority(q, id+"/issue-alternatives/"+rubric, requirements, compared, value.String(value.Obj(proof["question_previous"])[rubric]), q.PreviousProof); err != nil {
				return err
			}
			if q.PreviousProof != "" {
				previous := value.Obj(history[q.PreviousProof])
				if previous == nil || value.MustDigest(previous) != q.PreviousProof {
					return errors.New("selection lost original previous proof")
				}
				found := false
				for _, choice := range value.Obj(previous["choices"]) {
					found = found || choice == q.Previous
				}
				if !found {
					return errors.New("selection previous option differs from original proof")
				}
				if err = r.verifyDevelopmentProof(ctx, previous, id, value.String(previous["requirements"]), false); err != nil {
					return err
				}
			}
			selected = reports[fmt.Sprintf("resolution-%d", i)].Report
			if selected["mode"] != "manual" || selected["choice"] != q.Answer.Interpretation || selected["user_source"] != q.Answer.Source {
				return errors.New("manual alternatives evidence differs from original answer")
			}
			policy = value.Merge(policy, value.Map{"mode": "semi-manual"})
		} else if selected["mode"] != "auto" {
			return errors.New("missing sourced manual alternatives choice")
		}
		choice, err := alternatives.AssessedSelection(compared, policy, selected)
		if err != nil {
			return err
		}
		if choice == nil || choice != value.Obj(proof["choices"])[rubric] || choice != selected["choice"] {
			return errors.New("alternatives choice differs from verified original")
		}
		if err = selectionReasons(selected, compared, choice); err != nil {
			return err
		}
	}
	return r.verifyDevelopmentDesigns(proof)
}

// verifyDevelopmentDesigns is used both when producing a proof and by its
// independent consumer. Exact material disagreement cannot release one design.
func (r *Runtime) verifyDevelopmentDesigns(proof value.Map) error {
	winner := ""
	for scope, raw := range value.Obj(proof["choices"]) {
		compared, err := r.developmentComparison(proof, scope)
		if err != nil {
			return err
		}
		design, err := developmentApproach(compared, value.String(raw))
		if err != nil {
			return err
		}
		if winner != "" && winner != design {
			return errors.New("scoped whole-problem designs conflict; explicit reassessment required")
		}
		winner = design
	}
	if winner == "" {
		return errors.New("missing scoped whole-problem design")
	}
	return nil
}

// developmentComparison reads only an already verified immutable proof outcome.
func (r *Runtime) developmentComparison(proof value.Map, scope string) (value.Map, error) {
	read := func(name string) (Outcome, error) {
		ref := value.Obj(value.Obj(proof["stages"])[name])
		raw, err := r.Engine.Lifecycle.Outcome(value.Map{"result": ref["result"]})
		if err != nil {
			return Outcome{}, err
		}
		var out Outcome
		if err = decodeOutcome(raw, &out); err != nil {
			return Outcome{}, err
		}
		return out, nil
	}
	assessment, err := read("assessment")
	if err != nil {
		return nil, err
	}
	assessed, err := claimedDevelopmentAssessment(assessment, proof["assessment_output_contract"])
	if err != nil {
		return nil, err
	}
	for i, raw := range value.List(assessed["rubrics"]) {
		if value.Obj(raw)["id"] == scope {
			primary, verification := comparisonProofNames(proof, i)
			options, err := read(primary)
			if err != nil {
				return nil, err
			}
			var evidence Outcome
			if verification != "" {
				evidence, err = read(verification)
				if err != nil {
					return nil, err
				}
			}
			return scopedDevelopmentComparison(proof, assessment, scope, options, evidence)
		}
	}
	return nil, errors.New("previous selected scope has no original comparison")
}

// Local option IDs and refreshed scores are not design identity. Exact material
// design equality is deliberately conservative: changed prose needs a sourced
// choice rather than a model assertion that two designs are equivalent.
func developmentApproach(compared value.Map, choice string) (string, error) {
	design, err := developmentMaterialDesign(compared, choice)
	if err != nil {
		return "", err
	}
	return value.MustDigest(design), nil
}

func developmentMaterialDesign(compared value.Map, choice string) (value.Map, error) {
	for _, raw := range value.List(compared["solutions"]) {
		option := value.Obj(raw)
		if option["id"] != choice {
			continue
		}
		design := value.Map{}
		for _, key := range []string{"approach", "components", "pros", "cons", "handled_edges", "unhandled_edges", "complexity_reason", "intrusiveness_reason", "feasibility_reason", "recommendation_reason"} {
			if !value.Text(option[key]) {
				return nil, errors.New("previous approach lacks material design evidence")
			}
			design[key] = option[key]
		}
		return design, nil
	}
	return nil, errors.New("previous chosen approach absent from original comparison")
}

// DevelopmentAlternatives is consumed by the actual PR routing controller. It
// follows the manifest's origin reference without moving task keys or treating
// historical alternatives as fresh CI, implementation alignment or permission.
var errDevelopmentRequirementsChanged = errors.New("development requirements changed; resume the original alternatives with explicit reassessment")

func (r *Runtime) DevelopmentAlternatives(ctx context.Context) (value.Map, error) {
	if r.PR == "" {
		return nil, nil
	}
	locations := r.Locations
	if locations.Home == "" && locations.Env == nil && r.Engine != nil {
		locations = r.Engine.Config.Locations
	}
	store, err := tasks.New(locations, r.Repository, r.PR, r.Directory)
	if err != nil {
		return nil, err
	}
	origin, err := store.DevelopmentOrigin()
	if err != nil || origin == nil {
		return nil, err
	}
	original, err := plugin.RetainedDevelopment(locations, value.String(origin["request"]))
	if err != nil {
		return nil, err
	}
	if original.LinkedPR == "" || original.SelectedDevelopment.Repository != origin["repository"] {
		return nil, errors.New("development association requires reconciliation of its original local receipt")
	}
	bound := original.LinkedRepository
	if bound == "" {
		bound = original.SelectedDevelopment.Repository
	}
	linked, err := tasks.Identity(bound, original.LinkedPR)
	if err != nil {
		return nil, err
	}
	if !value.Equal(linked, store.Subject) {
		return nil, errors.New("development origin belongs to another PR")
	}
	w, err := tasks.OpenWorkflow(locations, value.String(origin["request"]), r.Directory)
	if err != nil {
		return nil, err
	}
	historical := Runtime{Locations: locations, Engine: &Engine{Lifecycle: w}}
	if r.Engine != nil {
		historical.Engine.Integrations = r.Engine.Integrations
	}
	proof, err := historical.developmentProof(ctx)
	if err != nil {
		return nil, err
	}
	if proof == nil {
		return nil, errors.New("linked development has no verified issue alternatives")
	}
	current, err := plugin.CurrentDevelopment(ctx, locations, value.String(origin["request"]), r.API)
	if err != nil {
		return nil, err
	}
	if value.MustDigest(current) != proof["requirements"] {
		return nil, errDevelopmentRequirementsChanged
	}
	if err = historical.RequireDevelopmentAlternatives(ctx, value.String(origin["request"]), value.String(proof["requirements"])); err != nil {
		return nil, err
	}
	return value.Map{"origin": origin, "proof": proof, "historical": true}, nil
}

const initialDevelopmentInstructions = "Implement the selected whole-issue design up to its first draft publication boundary. Read the full requirements, original request and selected designs. When the original request or authorized requirements explicitly assign a later change or repair after draft publication or after CI on the published revision, leave that later work out of this checkout, even if it edits the same file. Stop after the first revision and its assigned local validation. If the first revision intentionally produces a failing check after publication, preserve that required intermediate behavior. For assigned local tests, check validation_policy after edits and use refresh_validation when an existing recipe is unavailable or needs refresh. Run only the originally registered operations and cite their exact receipt digests. Assess checklist completion against this first assignment only. Mark its deliverables completed when all assigned first-stage deliverables are done. Put explicitly deferred work and its future checkpoints in evidence or findings for Go-managed PR iteration. Leave every missing first-stage requirement or unverified required validation item unfinished and report complete false. If no later work is explicitly staged, implement the complete requirements."

// implementDevelopment is the first real editable child after verified whole-issue
// selection. Publication/iteration remain separate controller obligations.
func (r *Runtime) implementDevelopment(ctx context.Context, request Request, requirements, proof value.Map, current func(context.Context) (value.Map, error)) (Outcome, error) {
	target := value.MustDigest(requirements)
	if err := r.verifyDevelopmentGoverning(ctx, proof, request.Validation); err != nil {
		return Outcome{}, err
	}
	if err := r.RequireDevelopmentAlternatives(ctx, request.ID, target); err != nil {
		return Outcome{}, err
	}
	original, err := plugin.RetainedDevelopment(r.Locations, request.ID)
	if err != nil {
		return Outcome{}, err
	}
	if r.Effects == nil || r.Workspace == nil {
		return developmentBlocked(request, "implementation", value.Map{"reason": "issue alternatives verified; managed implementation requires its task store and owned workspace", "alternatives": proof, "implementation_prerequisite_verified": true}), nil
	}
	if original.LinkedPR != "" {
		original, err = plugin.RetainedDevelopmentAuthority(ctx, r.Locations, request.ID)
		if err != nil {
			return Outcome{}, err
		}
		return r.continueDevelopmentIteration(ctx, request, original, requirements, proof)
	}
	if recovered, available, err := r.resumeInitialDevelopment(ctx, request, requirements, proof); available || err != nil {
		return recovered, err
	}
	if err := r.ReconcileImplementationEffects(ctx); err != nil {
		return developmentBlocked(request, "implementation", nil), err
	}
	designs := value.Map{}
	for scope, choice := range value.Obj(proof["choices"]) {
		comparison, err := r.developmentComparison(proof, scope)
		if err != nil {
			return Outcome{}, err
		}
		for _, raw := range value.List(comparison["solutions"]) {
			if value.Obj(raw)["id"] == choice {
				designs[scope] = raw
			}
		}
	}
	inputs := value.Map{"requirements": requirements, "selected_designs": designs, "alternatives_evidence": proof, "original_request": request.Invocation.Instructions}
	if serviceIssue(ctx) {
		investigation, err := r.verifiedInvestigation(proof)
		if err != nil {
			return Outcome{}, err
		}
		inputs["investigation"] = investigation
	}
	if scope, supplied := request.Inputs["decision_scope"]; supplied {
		inputs["decision_scope"] = scope
	}
	firstDraft := original.Development != nil && original.Development.InitialPublication != nil
	instructions := "Implement the complete supplied requirements using the selected whole-issue design."
	if firstDraft {
		instructions = initialDevelopmentInstructions
	}
	instructions += " Use only supplied source-effect and validation capabilities. Preserve foreign work and original authority; report incomplete when a binding gate or reconciliation blocks work. Go owns task recovery, validation scheduling and publication. Return original evidence and the required completion checklist."
	child := Request{ID: request.ID + "/implementation", Role: "implementation", Invocation: config.Invocation{Instructions: instructions, Agent: request.Invocation.Agent, Required: true}, Inputs: inputs, Validation: request.Validation, ValidationProfile: request.ValidationProfile, DecisionPolicies: request.DecisionPolicies, Binding: request.Binding, policyRoot: request.ID, policyOrigins: []string{request.ID, request.ID + "/implementation"}}
	child.commitController = &request
	child.initialDevelopmentDraft = firstDraft
	if firstDraft {
		child = child.withControllerEvidence("alternatives_evidence", proof)
		child.initialDecisionRead, err = r.pinInitialDevelopmentDecisionRead(ctx, child)
		if err != nil {
			return developmentBlocked(request, "implementation", nil), err
		}
	}
	if err := r.retireSupersededCommitPreparation(ctx, child); err != nil {
		return developmentBlocked(request, "commit-preparation", nil), err
	}
	out, err := r.Engine.execute(ctx, child, []string{config.DevelopSkill})
	if err != nil || !outcomeSatisfied(out) {
		return developmentBlocked(request, "implementation", value.Map{"implementation": out}), err
	}
	fresh, err := current(ctx)
	if err != nil || value.MustDigest(fresh) != target {
		return developmentBlocked(request, "requirements", nil), errors.Join(err, errors.New("requirements changed during implementation; needs-refresh"))
	}
	if err = r.verifyDevelopmentGoverning(ctx, proof, request.Validation); err != nil {
		return developmentBlocked(request, "alternatives", nil), err
	}
	ctx = integrationContext(ctx, out.Integrations)
	request.commitImplementation = out.NativeEvidence
	if firstDraft {
		// Every chosen scoped design already passed the exact material design
		// equality gate. Keep one copy and the original admitted requirements.
		choices := value.Obj(proof["choices"])
		scopes := slices.Sorted(maps.Keys(choices))
		if len(scopes) == 0 {
			return developmentBlocked(request, "commit-preparation", nil), errors.New("commit preparation lost the original selected design")
		}
		scope := scopes[0]
		design, err := developmentMaterialDesign(value.Map{"solutions": []any{designs[scope]}}, value.String(choices[scope]))
		if err != nil {
			return developmentBlocked(request, "commit-preparation", nil), err
		}
		request.commitFirstDraft = value.Map{"requirements": requirements, "original_request": request.Invocation.Instructions,
			"selected_design": design, "requirements_sha256": target}
	}
	prepared, err := r.PrepareDevelopmentCommits(ctx, request)
	if err != nil {
		return developmentBlocked(request, "commit-preparation", value.Map{"implementation": out}), err
	}
	original, err = plugin.RetainedDevelopment(r.Locations, request.ID)
	if err != nil {
		return developmentBlocked(request, "draft", nil), err
	}
	if original.Development.InitialPublication != nil {
		published, err := r.PublishInitialDraft(ctx, request, prepared)
		if err != nil {
			return developmentBlocked(request, "draft", value.Map{"implementation": out, "commits": prepared}), err
		}
		return developmentBlocked(request, "iteration", value.Map{"reason": "initial open draft publication verified; complete iteration remains a separate obligation", "initial_publication": published, "pr": published["pr"], "implementation_prerequisite_verified": true}), nil
	}
	return developmentBlocked(request, "draft", value.Map{"reason": "owned commits verified; original explicit initial publication authority is required", "implementation": out, "commits": prepared, "alternatives": proof, "implementation_prerequisite_verified": true}), nil
}

// Historical reports and native receipts remain immutable. These compact pins
// separately prove that the setup and selected decisions consumed by those
// reports still apply. Revalidation does not replay alternatives work.
func (r *Runtime) verifyDevelopmentGoverning(ctx context.Context, proof value.Map, validation *config.ValidationOptions) error {
	if err := r.verifyDevelopmentControls(proof); err != nil {
		return err
	}
	if len(value.Obj(proof["stages"])) == 0 {
		return errors.New("missing alternatives governing inputs; needs-refresh")
	}
	for _, raw := range value.Obj(proof["stages"]) {
		if err := r.verifyDevelopmentStageGoverning(ctx, value.Obj(raw), validation); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) verifyDevelopmentStageGoverning(ctx context.Context, ref value.Map, validation *config.ValidationOptions) error {
	// These stages consumed repository evidence before a PR existed. Recheck
	// that original scope; the later PR overlay is selected separately by each
	// iteration assignment, rather than changing an accepted query's subject.
	if r.PR != "" {
		original := *r
		original.PR = ""
		original.Repository = r.developmentRepository()
		return original.verifyDevelopmentStageGoverning(ctx, ref, validation)
	}
	pin := value.Obj(ref["governing"])
	if pin == nil || !value.Text(pin["setup"]) || !value.Text(pin["decisions"]) {
		return errors.New("missing consumed alternatives governing evidence; needs-refresh")
	}
	child := Request{ID: value.String(ref["task"]), Role: "reviewer", Invocation: config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"}, Validation: validation}
	if pin["binding"] != nil {
		if err := policies.Decode(pin["binding"], &child.Binding); err != nil {
			return err
		}
	}
	fresh, err := r.RefreshSetupContext(ctx, child)
	if err != nil {
		return err
	}
	if value.MustDigest(fresh.Inputs["repository_setup"]) != pin["setup"] {
		return errors.New("consumed alternatives repository setup changed; needs-refresh")
	}
	if query := value.Obj(pin["decision_query"]); query != nil {
		var q decisions.Query
		if err = policies.Decode(query, &q); err != nil {
			return err
		}
		fresh, err = r.resolveDecisionContext(ctx, child, q)
		if err != nil {
			return err
		}
		if value.MustDigest(fresh.Inputs["repository_decisions"]) != pin["decisions"] {
			return errors.New("consumed alternatives repository decisions changed; needs-refresh")
		}
	} else if pin["decisions"] != value.MustDigest(nil) {
		return errors.New("missing consumed alternatives decision query; needs-refresh")
	}
	return nil
}

// Only relevant alternatives options and effective phase controls participate;
// the original agent/assignment remains pinned instead of replacing live input.
func (r *Runtime) developmentControls(agent value.Map) (config.Effective, value.Map, error) {
	settings, err := r.Engine.Config.Effective("dk-workflows:dk-issue-alternatives", r.developmentRepository(), r.Engine.Upstream, nil)
	if err != nil {
		return settings, nil, err
	}
	phases := value.Map{}
	for _, phase := range []string{"assessment", "comparison", "selection"} {
		call, err := r.Engine.Config.Configured(config.Invocation{Skill: "dk-workflows:dk-issue-alternatives", Agent: agent, Required: true}, r.developmentRepository(), r.Engine.Upstream)
		if err != nil {
			return settings, nil, err
		}
		behavior, err := r.Engine.Config.Behavior(call.Skill, phase, r.developmentRepository(), r.Engine.Upstream, call.Behavior, call.Options)
		if err != nil {
			return settings, nil, err
		}
		phases[phase] = value.Map{"invocation": call, "behavior": behavior.Fingerprint}
	}
	return settings, value.Map{"phase_controls": phases, "execution": r.Engine.ExecutionIdentity, "options": settings.Options}, nil
}
func (r *Runtime) verifyDevelopmentControls(proof value.Map) error {
	pin := value.Obj(proof["implementation_controls"])
	_, hasAgent := pin["agent"]
	if len(pin) != 3 || !hasAgent || !value.Equal(pin["version"], 1) || !value.Text(pin["fingerprint"]) || pin["agent"] != nil && value.Obj(pin["agent"]) == nil {
		return errors.New("missing alternatives configuration evidence; needs-refresh")
	}
	_, current, err := r.developmentControls(value.Obj(pin["agent"]))
	if err != nil {
		return err
	}
	if value.MustDigest(current) != pin["fingerprint"] {
		return errors.New("consumed alternatives options/behavior changed; needs-refresh")
	}
	return nil
}

func (r *Runtime) developmentRepository() string {
	if r.DevelopmentRepository != "" {
		return r.DevelopmentRepository
	}
	return r.Repository
}
