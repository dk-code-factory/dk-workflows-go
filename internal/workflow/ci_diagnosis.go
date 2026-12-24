package workflow

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

const ciDiagnosisEvidence = "ci_failure_evidence"
const ciDiagnosisCurrentBlockersVersion = "current-blockers-v1"
const ciDiagnosisRawVersion = "ci-repair-diagnosis-raw-v1"

func (r *Runtime) newCIDiagnosisContract(request Request) string {
	switch r.ciRepairProvider(request) {
	case agents.Claude:
		return tasks.StructuredCIRepairDiagnosisVersion
	case agents.Codex:
		return ciDiagnosisRawVersion
	default:
		return ""
	}
}

func (r *Runtime) usesClaudeCIRepair(request Request) bool {
	return r.ciRepairProvider(request) == agents.Claude
}

func (r *Runtime) ciRepairProvider(request Request) agents.Provider {
	managed, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok {
		return ""
	}
	worker, ok := managed.Worker.(*SDKWorker)
	if !ok {
		return ""
	}
	provider, _ := worker.selection(request)
	return provider
}

func ciRepairDiagnosis(request Request) bool {
	return request.ciDiagnosisContract != "" && request.Role == "reviewer" && request.Invocation.Skill == "" &&
		request.hasControllerEvidence(ciDiagnosisEvidence)
}

func (r *Runtime) bindCIDiagnosis(ctx context.Context, diagnose, parent Request, evidence value.Map, contract string, currentBlockers bool) (Request, error) {
	diagnose.ciDiagnosisContract = contract
	diagnose.ciDiagnosisCurrentBlockers = currentBlockers
	if contract == ciDiagnosisRawVersion {
		diagnose.Invocation.Instructions += " Include findings, evidence and concerns as arrays. Use [] when an array has no entries."
	}
	if currentBlockers {
		diagnose.Invocation.Instructions += ciDiagnosisCurrentBlockersGuide
	}
	diagnose = diagnose.withControllerEvidence(ciDiagnosisEvidence, evidence)
	if review, ok := ctx.Value(publishedReviewKey{}).(publishedReview); ok {
		if parent.development == nil || parent.development.ID != review.id {
			return Request{}, errors.New("CI diagnosis requires the exact originating development scope")
		}
		alternatives := value.Obj(parent.Inputs["development_alternatives"])
		if !parent.hasControllerEvidence("development_alternatives") {
			// The CI finalizer can inherit the private authority without its
			// input projection. Re-read through the normal originating proof gate.
			var err error
			alternatives, err = r.DevelopmentAlternatives(ctx)
			if err != nil {
				return Request{}, err
			}
		}
		if value.MustDigest(alternatives) != parent.development.Evidence || value.MustDigest(alternatives["proof"]) != review.proof {
			return Request{}, errors.New("CI diagnosis original development scope changed")
		}
		diagnose = diagnose.withControllerEvidence("ci_diagnosis_scope", review.evidence)
	}
	return diagnose, nil
}

func ciDiagnosisOutputSchema(request Request) (value.Map, error) {
	if request.ciDiagnosisContract != tasks.StructuredCIRepairDiagnosisVersion || !ciRepairDiagnosis(request) {
		return nil, errors.New("structured CI diagnosis requires captured failed job evidence")
	}
	evidence := value.Obj(request.Inputs[ciDiagnosisEvidence])
	names := map[string]bool{}
	for _, raw := range value.List(evidence["failures"]) {
		row := value.Obj(raw)
		if !value.Text(row["name"]) || !value.Text(row["log_ref"]) {
			return nil, errors.New("structured CI diagnosis requires each failed job's exact name and log reference")
		}
		names[value.String(row["name"])] = true
	}
	if len(names) == 0 {
		return nil, errors.New("structured CI diagnosis requires at least one named failed job")
	}
	schema := developmentCompletionOutputSchema()
	fields := value.Obj(schema["properties"])
	text := value.Map{"type": "string"}
	texts := value.Map{"type": "array", "items": text}
	row := value.Map{
		"name":           value.Map{"type": "string", "enum": slices.Sorted(maps.Keys(names))},
		"kind":           value.Map{"type": "string", "enum": []string{"code", "format", "rerun", "unknown"}},
		"reason":         text,
		"named_failures": texts,
		"references":     texts,
	}
	fields["concerns"] = texts
	if request.ciDiagnosisCurrentBlockers {
		fields["concerns"] = value.Map{"type": "array", "items": text,
			"description": "Unresolved material blockers of the assigned current diagnosis. Put resolved or nonblocking observations and later checkpoints in evidence. Return [] when none remain."}
	}
	fields["diagnoses"] = value.Map{"type": "array", "items": value.Map{
		"type": "object", "properties": row, "required": slices.Sorted(maps.Keys(row)), "additionalProperties": false,
	}}
	schema["required"] = slices.Sorted(maps.Keys(fields))
	return schema, nil
}

const ciDiagnosisGuide = " This is a read-only diagnosis of the exact failing CI jobs and attempts. Use each assigned failures[].name verbatim in diagnoses; list step and test names separately in named_failures. Include that job's exact log_ref in references. For checklist validation, inspect the supplied failed job log and any material test source or saved plan. Local tests are assigned to implementation and do not determine whether this diagnosis is complete. A bounded log window omits other bytes. If it contains the decisive failure, use that evidence; if decisive evidence is missing, report incomplete. Distinguish the admitted staged change in ci_diagnosis_scope, when supplied, from historical baseline behavior. Preserve applicable confirmed constraints and mark genuine unresolved material concerns unfinished. Do not claim new authority or run tests. Cite short excerpts once and keep the original report within 8192 bytes."

const ciDiagnosisCurrentBlockersGuide = " Use concerns only for unresolved material blockers of the assigned CI diagnosis. Put resolved or nonblocking scope observations and later implementation, test, CI, and readiness checkpoints in evidence. Return concerns as an empty array when no current blocker remains. Mark the diagnosis incomplete for any unresolved material blocker."
