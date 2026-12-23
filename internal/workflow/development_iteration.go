package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// The manager saves the association before re-entering Develop. This child uses
// the original control and budget owner; PR-native results keep their PR subject.
// Its selected route, tasks, validation and finalizers run through the ordinary
// engine, including unsupported-controller and native recovery boundaries.
func (r *Runtime) continueDevelopmentIteration(ctx context.Context, request Request, original plugin.Input, requirements, proof value.Map) (Outcome, error) {
	blocked := func(detail value.Map) Outcome {
		return developmentBlocked(request, "iteration", value.Merge(value.Map{"pr": original.LinkedPR, "iteration_complete": false, "ready": false}, detail))
	}
	if original.LinkedPR == "" || r.PR != original.LinkedPR || r.Workspace == nil || r.Effects == nil {
		return blocked(nil), errors.New("development iteration requires its associated PR runtime and owned workspace")
	}
	subject, err := tasks.Identity(r.Repository, r.PR)
	if err != nil || !value.Equal(r.Effects.Subject, subject) {
		return blocked(nil), errors.Join(err, errors.New("development iteration requires the associated PR task store"))
	}
	if _, err = r.DevelopmentAlternatives(ctx); err != nil {
		return blocked(nil), err
	}
	pin, err := r.ObserveBoundary(ctx, "semantic", request)
	if err != nil {
		return blocked(nil), plugin.DevelopmentIterationStop(ctx, r.Engine.Lifecycle, request.ID, original, err)
	}
	if !pin.Pull.Draft {
		return blocked(nil), errors.New("development iteration requires an open draft; readiness has not been established")
	}
	if err = github.RequireWriteAccess(ctx, r.API, pin.Pull); err != nil {
		return blocked(nil), err
	}
	child, err := r.developmentIterationRequest(request)
	if err != nil {
		return blocked(nil), err
	}
	if err = r.Engine.Preflight(child); err != nil {
		return blocked(nil), err
	}
	ctx, err = r.readinessValidationContext(ctx, request, original, pin)
	if err != nil {
		return blocked(nil), err
	}
	if original.Development != nil && original.Development.InitialPublication != nil && managesReadiness(original) {
		review, err := r.publishedDevelopmentReview(ctx, request.ID, original.Request, requirements, proof)
		if err != nil {
			return blocked(nil), err
		}
		ctx = context.WithValue(ctx, publishedReviewKey{}, review)
	}
	workCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	guard := &developmentStopGuard{control: r.Engine.Lifecycle, id: request.ID, original: original, cancel: cancel}
	workCtx = context.WithValue(workCtx, developmentStopKey{}, guard)
	before, observe := r.Engine.BeforeWorkspace, r.Engine.ObserveFailure
	r.Engine.BeforeWorkspace = func(ctx context.Context, child Request) error {
		if err := plugin.CheckDevelopmentIterationStop(ctx, r.Engine.Lifecycle, request.ID, original); err != nil {
			return err
		}
		if before != nil {
			return before(ctx, child)
		}
		return nil
	}
	r.Engine.ObserveFailure = func(ctx context.Context, child Request, cause error) error {
		// Observe typed failures before optional children become outcome text,
		// including any error returned by the previously installed observer.
		if observe != nil {
			cause = joinObservedFailure(cause, observe(ctx, child, cause))
		}
		return guard.observe(ctx, cause)
	}
	defer func() {
		// execute joins every child before returning; no child retains these hooks.
		r.Engine.BeforeWorkspace, r.Engine.ObserveFailure = before, observe
	}()
	out, runErr := r.Engine.execute(workCtx, child, []string{config.DevelopSkill})
	// Child failures were observed before aggregation, including optional work.
	// Also retain any terminal cause in the aggregate's wrapped or joined tree.
	runErr = plugin.DevelopmentIterationStop(ctx, r.Engine.Lifecycle, request.ID, original, runErr)
	// Observe again even after failure. Historical receipts never establish the
	// current PR lifecycle, and unavailable readback cannot release readiness.
	fresh, boundaryErr := r.ObserveBoundary(ctx, "semantic", child)
	if boundaryErr == nil {
		// Every selected current-head obligation is revalidated by the fix
		// controller after owned repairs or compatible integration. This outer
		// observation preserves PR identity and lifecycle, rather than requiring
		// the initial iteration head to remain unchanged forever.
		pinned := out.reviewRevision == ""
		boundaryErr = pin.Check(fresh, pinned, pinned, pinned)
	}
	if boundaryErr == nil && !fresh.Pull.Draft {
		boundaryErr = errors.New("PR left draft before development readiness was established")
	}
	if boundaryErr != nil {
		boundaryErr = plugin.DevelopmentIterationStop(ctx, r.Engine.Lifecycle, request.ID, original, boundaryErr)
	}
	if boundaryErr == nil && out.reviewRevision != "" {
		revisionCtx := ctx
		if out.reviewFeedback {
			revisionCtx = context.WithValue(revisionCtx, feedbackCycleKey{}, true)
		}
		current, err := r.fixRevision(revisionCtx, child)
		if err != nil || current != out.reviewRevision {
			boundaryErr = errors.Join(err, errors.New("selected current-head review coverage changed before iteration acceptance; needs-refresh"))
		}
	}
	if boundaryErr == nil && runErr == nil {
		boundaryErr = checkIntegrationProofs(ctx, r.Engine.Integrations, out.Integrations)
	}
	done := runErr == nil && boundaryErr == nil && iterationObligationsSatisfied(out)
	report := value.Map{"iteration": out, "iteration_complete": done, "ready": false, "pr": r.PR}
	if done {
		if !managesReadiness(original) {
			report["reason"] = "the original request must explicitly authorize managing readiness"
			return developmentBlocked(request, "readiness", report), nil
		}
		out, err := r.markDevelopmentReady(integrationContext(ctx, out.Integrations), request, child, original, out, report)
		return out, plugin.DevelopmentIterationStop(ctx, r.Engine.Lifecycle, request.ID, original, err)
	}
	return blocked(report), errors.Join(runErr, boundaryErr)
}

func (r *Runtime) developmentIterationRequest(request Request) (Request, error) {
	call, err := r.Engine.Config.Configured(config.Invocation{Skill: "dk-workflows:dk-pr-iter", Instructions: request.Invocation.Instructions, Agent: request.Invocation.Agent, Required: true}, r.Repository, r.Engine.Upstream)
	if err != nil {
		return Request{}, err
	}
	return Request{ID: request.ID + "/pr-iteration", Invocation: call, Inputs: value.Merge(request.Inputs, value.Map{}), Validation: request.Validation, ValidationProfile: request.ValidationProfile, DecisionPolicies: request.DecisionPolicies, policyRoot: request.ID, policyOrigins: []string{request.ID, request.ID + "/pr-iteration"}}, nil
}

// An explicitly optional configured reviewer may be omitted when another
// accepted ordinary reviewer establishes current coverage.
func iterationObligationsSatisfied(out Outcome) bool {
	return iterationOutcomeSatisfied(out, currentFixReview(out))
}

func iterationOutcomeSatisfied(out Outcome, currentReview bool) bool {
	if currentReview && omittedConfiguredReview(out) {
		return true
	}
	if !outcomeSatisfied(out) || out.Report["complete"] == false || !clearReviewReport(out.Report) {
		return false
	}
	if children, ok := out.Report["tasks"].([]Outcome); ok {
		for _, child := range children {
			if !iterationOutcomeSatisfied(child, currentReview) {
				return false
			}
		}
	}
	return true
}
