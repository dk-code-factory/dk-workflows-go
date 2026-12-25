package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type managedCompletionKey struct{}

// checkCompletion runs only the retained acceptance obligation. Native primary
// claims, originals and retry/review allowances are never replaced here.
func (w *ManagedWorker) checkCompletion(ctx context.Context, request Request, captured tasks.Capture) (Outcome, error) {
	outcomeID := request.ID
	if (request.DecisionPolicies != nil || request.development != nil) && request.policyDelivery != policyDeliveryDigest(request) {
		return Outcome{ID: outcomeID}, errors.New("completion requires the original prepared policy assignment")
	}
	// Reconstruct the exact prepared request, including captured logical file
	// names, before native tools are installed on a resumed completion worker.
	prepared, current, start, err := w.prepare(ctx, request)
	if err != nil {
		return Outcome{ID: outcomeID}, err
	}
	request = prepared
	if current.Key != captured.Key || current.Fingerprint != captured.Fingerprint || !value.Equal(current.Checklist, captured.Checklist) {
		return Outcome{ID: outcomeID}, errors.New("completion assignment changed before admission")
	}
	historicalIdentity := ""
	if request.ReviewerPhase != "" {
		manifest, err := w.Store.Read()
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		entry := value.Obj(value.Obj(manifest["entries"])[captured.Key])
		marker := value.Obj(entry["go_reviewer_phase"])
		spec, err := w.Spec(ctx, request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		historicalIdentity = value.String(marker["identity"])
		if historicalIdentity == "" || marker["run"] != w.Start.Run || spec["go_reviewer_identity"] != historicalIdentity || start.OnceIdentity != historicalIdentity {
			return Outcome{ID: request.ID}, errors.New("historical completion assignment changed")
		}
		original := value.Obj(entry["components"])
		captured.Components, captured.Fingerprint = original, value.MustDigest(original)
	}
	assignment, err := w.Store.CapturedAssignment(captured)
	if err != nil {
		return Outcome{ID: outcomeID}, err
	}
	originalRequest := value.Obj(assignment["request"])
	if historicalIdentity != "" {
		request.sourceFiles = map[string]bool{}
		for name := range value.Obj(assignment["source_files"]) {
			request.sourceFiles[name] = true
		}
	}
	state, err := w.Store.BeginCompletion(ctx, captured)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	round := value.String(state["round"])
	check := request
	check.ID = tasks.CompletionAssignment(captured.Key, round)
	check.retainedCompletionCheck = true
	switch value.Obj(captured.Components["native_review"])["skill_version"] {
	case tasks.StructuredDevelopmentAssessmentVersion, tasks.StructuredDevelopmentComparisonVersion, tasks.StructuredComparisonPartVersion, tasks.StructuredCommitAssessmentVersion, tasks.StructuredCIRepairCommitAssessmentVersion, tasks.StructuredPublishedDevelopmentReviewVersion, tasks.StructuredCIRepairDiagnosisVersion:
		check.nativeOutputSchema = nil
	case tasks.StructuredInitialDevelopmentVersion, tasks.StructuredCIRepairImplementationVersion:
		// The checklist checks retained effects without an implementation claim.
		check.nativeOutputSchema, check.Role, check.editAllowed = nil, "reviewer", false
	}
	check.Invocation.Instructions = "Check completion of the retained assignment only. Inspect supplied immutable primary evidence, verify every required completion item, and return the structured checklist with evidence or unfinished reasons. Do not repeat primary analysis or retry external actions. Reconcile external effects through their controller journals."
	checkInputs := value.Obj(originalRequest["inputs"])
	if historicalIdentity != "" {
		checkInputs = value.Merge(checkInputs, value.Map{"historical_completion_only": true})
	}
	check.Inputs = value.Merge(checkInputs, value.Map{"completion_only": true, "primary_result": state["primary"], "primary_report": state["primary_report"], "completion_round": round, "primary_assignment": value.Map{"request": originalRequest, "configured_options": assignment["configured"], "selected_behavior": assignment["selected_behavior"], "fingerprint": captured.Fingerprint}})
	check.Checklist = captured.Checklist
	check.Validate = nil
	if check.DecisionPolicies != nil || check.development != nil {
		check.policyDelivery = policyDeliveryDigest(check)
	}
	out, workErr := w.Worker.Execute(context.WithValue(ctx, managedCompletionKey{}, true), check)
	// Acceptance changes during a check preserve the active round as uncertain.
	captureCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordGrace)
	defer cancel()
	spec, err := w.Spec(captureCtx, request)
	if err != nil {
		return Outcome{ID: request.ID}, errors.Join(workErr, err)
	}
	fresh, err := tasks.CaptureSpec(captureCtx, spec)
	if err != nil || historicalIdentity == "" && fresh.Fingerprint != captured.Fingerprint || historicalIdentity != "" && spec["go_reviewer_identity"] != historicalIdentity || !value.Equal(fresh.Checklist, captured.Checklist) {
		return Outcome{ID: request.ID}, errors.Join(workErr, err, errors.New("completion inputs changed; retain unresolved round"))
	}
	if workErr != nil {
		if terminalErr := w.Store.FailCompletion(captureCtx, captured, round, out.Original, out.NativeReceipt); terminalErr == nil {
			return Outcome{ID: outcomeID}, workErr
		} else {
			workErr = errors.Join(workErr, terminalErr)
		}
		stopErr := w.Store.StopCompletion(captureCtx, captured, round, out.Accepted, out.Original, out.NativeReceipt)
		return Outcome{ID: request.ID}, errors.Join(workErr, stopErr)
	}
	accepted, err := w.Store.FinishCompletion(captureCtx, captured, round, out.Original, out.Report, out.NativeReceipt)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	saved, reference, err := w.Store.TerminalAttempt(captured.Key, value.String(state["claim"]))
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	result, err := restoredTerminal(saved, outcomeID)
	if err != nil {
		return Outcome{ID: outcomeID}, err
	}
	result.Complete = accepted
	result.Report, err = w.Store.Report(captured.Key, reference)
	if err != nil {
		return Outcome{ID: outcomeID}, err
	}
	result.Report = value.Merge(result.Report, value.Map{"complete": accepted})
	if accepted && request.Validate != nil {
		if err := request.Validate(result.Report); err != nil {
			result.Complete = false
			result.Report = value.Merge(result.Report, value.Map{"complete": false})
			return result, err
		}
	}
	if !accepted {
		return result, errors.New("required completion checks remain unfinished")
	}
	return result, err
}
