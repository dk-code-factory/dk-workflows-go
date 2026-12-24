package workflow

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

var comparisonReceiptDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

const (
	comparisonOptionsPart        = "comparison-options"
	comparisonEvidencePart       = "comparison-evidence"
	comparisonPartsVersion       = 2
	earlierDesignDeliveryControl = "go_development_earlier_design_delivery"
	earlierDesignDeliveryVersion = 1
	comparisonChecklistControl   = "go_development_comparison_checklist"
	comparisonChecklistSingle    = "report-references-v1"
	comparisonChecklistSubset    = "report-references-v2"
)

const comparisonCriteriaDeliveryControl = "go_development_comparison_criteria_delivery"
const comparisonCriteriaDeliveryVersion = 1

const comparisonDecisionReadControl = "go_development_comparison_decision_read"
const comparisonReportReadControl = "go_development_comparison_report_read"
const comparisonReportReadVersion = 1
const comparisonEvidenceReadGuideVersion = 2

func validComparisonReportReadVersion(pin any) bool {
	return value.Equal(pin, comparisonReportReadVersion) || value.Equal(pin, comparisonEvidenceReadGuideVersion)
}

// Version 1 scopes the focused reader to verification. Version 2 adds
// option analysis and version 3 adds the automatic selection assignment.
const comparisonDecisionReadVersion = 1
const comparisonOptionDecisionReadVersion = 2
const comparisonSelectionDecisionReadVersion = 3

func validComparisonDecisionReadVersion(pin any) bool {
	return value.Equal(pin, comparisonDecisionReadVersion) || value.Equal(pin, comparisonOptionDecisionReadVersion) ||
		value.Equal(pin, comparisonSelectionDecisionReadVersion)
}

func developmentComparisonPart(request Request) string {
	if request.BehaviorRole == "comparison" && developmentAlternativesReviewer(request) {
		return request.comparisonPart
	}
	return ""
}

// A saved comparison keeps its original protocol. New managed SDK workflows
// use the two-part protocol, including after either new child is interrupted.
func (r *Runtime) developmentProofVersion(ctx context.Context, request Request, prior value.Map) (int, error) {
	if prior != nil {
		return value.Int(prior["version"]), nil
	}
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok {
		return 1, nil
	}
	sdk, ok := worker.Worker.(*SDKWorker)
	if !ok {
		return 1, nil
	}
	call, err := r.Engine.Config.Configured(config.Invocation{Skill: "dk-workflows:dk-issue-alternatives", Agent: request.Invocation.Agent, Required: true}, r.developmentRepository(), r.Engine.Upstream)
	if err != nil {
		return 0, err
	}
	provider, _ := sdk.selection(Request{Invocation: call})
	supported := provider == agents.Claude || provider == agents.Codex
	version := 1
	err = r.Engine.Lifecycle.PolicyControl(ctx, func(control value.Map) error {
		if saved, exists := control["go_development_comparison_protocol"]; exists {
			if !value.Equal(saved, comparisonPartsVersion) || !supported {
				return errors.New("retained managed comparison protocol is invalid or unsupported")
			}
			if mode, present := control[comparisonChecklistControl]; present && (!validComparisonChecklistMode(mode) || provider != agents.Claude) {
				return errors.New("retained managed comparison checklist is invalid or unsupported")
			}
			if pin, present := control[comparisonCriteriaDeliveryControl]; present &&
				(!value.Equal(pin, comparisonCriteriaDeliveryVersion) || provider != agents.Claude) {
				return errors.New("retained managed comparison criteria delivery is invalid or unsupported")
			}
			if pin, present := control[comparisonDecisionReadControl]; present &&
				(!validComparisonDecisionReadVersion(pin) || provider != agents.Codex) {
				return errors.New("retained managed comparison decision read is invalid or unsupported")
			}
			if pin, present := control[comparisonReportReadControl]; present &&
				(!validComparisonReportReadVersion(pin) || provider != agents.Codex) {
				return errors.New("retained managed comparison report read is invalid or unsupported")
			}
			if mode, present := control[developmentAssessmentControl]; present && (mode != tasks.StructuredDevelopmentAssessmentVersion || provider != agents.Claude) {
				return errors.New("retained managed development assessment is invalid or unsupported")
			}
			if prompt, present := control[developmentAssessmentPromptControl]; present &&
				(!value.Equal(prompt, developmentAssessmentCompactPrompt) ||
					control[developmentAssessmentControl] != tasks.StructuredDevelopmentAssessmentVersion) {
				return errors.New("retained managed development assessment prompt is invalid")
			}
			version = comparisonPartsVersion
			return nil
		}
		for id := range value.Obj(control["tasks"]) {
			if strings.HasPrefix(id, request.ID+"/issue-alternatives/") {
				return nil
			}
		}
		// Reserve the later review contract before any development assignments.
		// Retained alternatives runs without this pin keep the original guide.
		if _, pinned := control[publishedReviewGuidanceControl]; !pinned {
			control[publishedReviewGuidanceControl] = publishedReviewCurrentBlockersVersion
		}
		if supported {
			version = comparisonPartsVersion
			control["go_development_comparison_protocol"] = version
			control[earlierDesignDeliveryControl] = earlierDesignDeliveryVersion
			if provider == agents.Codex {
				control[comparisonDecisionReadControl] = comparisonSelectionDecisionReadVersion
				control[comparisonReportReadControl] = comparisonEvidenceReadGuideVersion
			}
			if provider == agents.Claude {
				control[comparisonChecklistControl] = comparisonChecklistSubset
				control[comparisonCriteriaDeliveryControl] = comparisonCriteriaDeliveryVersion
				control[developmentAssessmentControl] = tasks.StructuredDevelopmentAssessmentVersion
				control[developmentAssessmentPromptControl] = developmentAssessmentCompactPrompt
			}
		}
		return nil
	})
	return version, err
}

func (r *Runtime) earlierDesignDelivery(ctx context.Context, protocol int) (bool, error) {
	if protocol != comparisonPartsVersion {
		return false, nil
	}
	var enabled bool
	err := r.Engine.Lifecycle.InspectPolicies(ctx, func(control value.Map) error {
		if version, exists := control[earlierDesignDeliveryControl]; exists {
			if !value.Equal(version, earlierDesignDeliveryVersion) {
				return errors.New("unsupported retained earlier design delivery")
			}
			enabled = true
		}
		return nil
	})
	return enabled, err
}

func comparisonPartName(phase string, rubric int) string { return fmt.Sprintf("%s-%d", phase, rubric) }

var comparisonChecklistReferences = map[string][]string{
	"scope":        {"alternative_coverage", "solutions"},
	"evidence":     {"evidence", "findings", "solutions"},
	"validation":   {"evidence", "findings", "solutions"},
	"deliverables": {"alternative_coverage", "solutions"},
}

func validComparisonChecklistMode(mode any) bool {
	return mode == comparisonChecklistSingle || mode == comparisonChecklistSubset
}

// The option phase cites its own retained report fields. The independent
// evidence phase still performs every checklist review with its own evidence.
func validateComparisonChecklistReferences(report value.Map, mode string) error {
	if !validComparisonChecklistMode(mode) {
		return errors.New("unsupported comparison checklist reference format")
	}
	if err := tasks.ValidateChecklistReport(tasks.CompletionChecklist(), report); err != nil {
		return err
	}
	for _, raw := range value.List(report["checklist"]) {
		item := value.Obj(raw)
		id, refs := value.String(item["id"]), value.List(item["evidence"])
		allowed := comparisonChecklistReferences[id]
		if mode == comparisonChecklistSingle && (len(refs) != 1 || item["reason"] != "" || !slices.Contains(allowed, value.String(refs[0]))) {
			return fmt.Errorf("comparison checklist %s requires one allowed report field reference", id)
		}
		if _, hasReason := item["reason"]; mode == comparisonChecklistSubset && (len(refs) > len(allowed) || hasReason) {
			return fmt.Errorf("comparison checklist %s requires only allowed distinct report field references", id)
		}
		seen := map[string]bool{}
		for _, ref := range refs {
			field := value.String(ref)
			if seen[field] || !slices.Contains(allowed, field) {
				return fmt.Errorf("comparison checklist %s contains an unknown or duplicate report field reference", id)
			}
			seen[field] = true
			if field == "alternative_coverage" && value.Text(report[field]) {
				continue
			}
			if len(value.List(report[field])) == 0 {
				return fmt.Errorf("comparison checklist %s references missing or empty %s", id, field)
			}
			if field == "evidence" || field == "findings" {
				for _, proof := range value.List(report[field]) {
					if !value.Text(proof) {
						return fmt.Errorf("comparison checklist %s references invalid %s", id, field)
					}
				}
			}
		}
	}
	return nil
}

// comparisonEvidenceBinding names only immutable evidence supplied by Go. The
// native verifier acknowledges this digest and cannot supply replacement data.
func comparisonEvidenceBinding(analysis Outcome, assessment, projected value.Map, settingsDigest string) (value.Map, error) {
	reference := analysis.NativeEvidence
	if reference["assignment"] != analysis.ID || reference["output_contract"] != tasks.StructuredComparisonPartVersion ||
		!comparisonReceiptDigest.MatchString(value.String(reference["hash"])) || reference["original_sha256"] != value.MustDigest(analysis.Report) ||
		!comparisonReceiptDigest.MatchString(settingsDigest) {
		return nil, errors.New("comparison evidence requires the exact original native option receipt")
	}
	binding := value.Map{
		"assignment": analysis.ID, "receipt": analysis.NativeEvidence,
		"options_sha256": value.MustDigest(analysis.Report), "assessment_sha256": value.MustDigest(assessment),
		"settings_sha256": settingsDigest,
	}
	// Bound delivery and retained proof independently check the rubric view
	// and the original SDK report when they use different representations.
	if digest := value.MustDigest(projected); digest != binding["assessment_sha256"] {
		binding["assessment_projection_sha256"] = digest
	}
	return binding, nil
}

func verifyComparisonEvidence(report, binding value.Map, rubric, target string) error {
	if report["complete"] != true || report["rubric"] != rubric || report["target_revision"] != target ||
		report["options_binding_sha256"] != value.MustDigest(binding) {
		return errors.New("comparison evidence does not verify the exact assigned options, rubric and target")
	}
	for key := range report {
		switch key {
		case "complete", "summary", "findings", "evidence", "checklist", "rubric", "target_revision", "options_binding_sha256":
		default:
			return fmt.Errorf("comparison evidence cannot supply %s", key)
		}
	}
	return alternatives.Evidence(report)
}

// The original receipts remain the two proof stages. Only the scoring input
// is composed, and the evidence phase can add evidence, never change an option.
func combineComparisonParts(analysis, verification value.Map) value.Map {
	combined := value.Clone(analysis).(value.Map)
	for _, field := range []string{"evidence", "findings"} {
		combined[field] = append(append([]any{}, value.List(analysis[field])...), value.List(verification[field])...)
	}
	return combined
}

func validDevelopmentProofVersion(proof value.Map) bool {
	mode, present := proof["comparison_checklist"]
	assessment, structured := proof["assessment_output_contract"]
	return value.Equal(proof["version"], 1) && !present && !structured || value.Equal(proof["version"], comparisonPartsVersion) &&
		(!present || validComparisonChecklistMode(mode)) &&
		(!structured || assessment == tasks.StructuredDevelopmentAssessmentVersion) &&
		comparisonReceiptDigest.MatchString(value.String(proof["comparison_settings_sha256"]))
}

func comparisonProofNames(proof value.Map, rubric int) (options, evidence string) {
	if value.Equal(proof["version"], comparisonPartsVersion) {
		return comparisonPartName("comparison", rubric), comparisonPartName(comparisonEvidencePart, rubric)
	}
	return comparisonPartName("comparison", rubric), ""
}

func scopedDevelopmentComparison(proof value.Map, originalAssessment Outcome, rubric string, analysis, verification Outcome) (value.Map, error) {
	assessment, err := claimedDevelopmentAssessment(originalAssessment, proof["assessment_output_contract"])
	if err != nil {
		return nil, err
	}
	target := value.String(proof["requirements"])
	switch value.Int(proof["version"]) {
	case 1:
		return alternatives.AssessedComparison(analysis.Report, assessment, rubric, target, false)
	case comparisonPartsVersion:
		if mode, present := proof["comparison_checklist"]; present {
			if err := validateComparisonChecklistReferences(analysis.Report, value.String(mode)); err != nil {
				return nil, err
			}
		}
		if verification.NativeEvidence["output_contract"] != tasks.StructuredComparisonPartVersion ||
			verification.NativeEvidence["original_sha256"] != value.MustDigest(verification.Report) {
			return nil, errors.New("comparison evidence has no exact native verification receipt")
		}
		binding, err := comparisonEvidenceBinding(analysis, originalAssessment.Report, assessment, value.String(proof["comparison_settings_sha256"]))
		if err != nil {
			return nil, err
		}
		if err = verifyComparisonEvidence(verification.Report, binding, rubric, target); err != nil {
			return nil, err
		}
		return alternatives.AssessedComparison(combineComparisonParts(analysis.Report, verification.Report), assessment, rubric, target, false)
	default:
		return nil, errors.New("unknown retained comparison proof version")
	}
}
