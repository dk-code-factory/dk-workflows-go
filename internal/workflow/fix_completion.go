package workflow

import (
	"context"
	"errors"
	"maps"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// The standard completion checks run in the selected plan. Only additional
// semantic guidance needs a separate read-only assessment.
func (r *Runtime) finishFix(ctx context.Context, req Request, out Outcome) (Outcome, error) {
	settings, err := r.Engine.Config.Effective(fixOwner, r.Repository, r.Engine.Upstream, req.Invocation.Options)
	if err != nil {
		return out, err
	}
	behavior, err := r.Engine.Config.Behavior(fixOwner, "completion", r.Repository, r.Engine.Upstream, req.Invocation.Behavior, req.Invocation.Options)
	if err != nil {
		return out, err
	}
	if !value.Text(settings.Options["completion_instructions"]) && !behavior.Overridden && behavior.Sources["append"] == "default" {
		return out, nil
	}
	if out.reviewFeedback {
		ctx = context.WithValue(ctx, feedbackCycleKey{}, true)
	}
	revision, err := r.fixRevision(ctx, req)
	if err != nil || out.reviewRevision != "" && revision != out.reviewRevision {
		return out, errors.Join(err, errors.New("fix inputs changed before completion assessment"))
	}
	instruction := behavior.Prompt + `

Assess only the selected plan and original assignment against the supplied results. Do not edit, publish, restore omitted stages or infer permission. Distinguish completion from PR readiness. Return complete, checklist, evidence, findings, selected_plan_complete (boolean), summary (private text) and remaining (array of outstanding obligations).`
	child := ciChild(req, req.ID+"/completion", "reviewer", instruction, value.Map{})
	child = child.withControllerEvidence("review_context", value.Map{
		"assignment": req.Invocation.Instructions, "revision": revision,
		"tasks": settings.Options["tasks"], "finalizers": settings.Options["finalizers"],
		"results": dependencyOutcomes([]Outcome{out}), "cycle_validation": out.Report["cycle_validation"],
	})
	child.Validate = validateFixCompletion
	assessed, err := r.verifiedReadOnlyPass(ctx, child, fixOwner, "selected_plan_complete", "summary", "remaining", "concerns", "blockers")
	if err != nil {
		return out, err
	}
	fresh, err := r.Engine.Config.Behavior(fixOwner, "completion", r.Repository, r.Engine.Upstream, req.Invocation.Behavior, req.Invocation.Options)
	if err != nil || fresh.Fingerprint != behavior.Fingerprint {
		return out, errors.Join(err, errors.New("fix completion guidance changed during assessment"))
	}
	plan, err := r.Engine.Config.Effective(fixOwner, r.Repository, r.Engine.Upstream, req.Invocation.Options)
	if err != nil || !value.Equal(plan.Options, settings.Options) {
		return out, errors.Join(err, errors.New("selected fix plan changed during assessment"))
	}
	current, err := r.fixRevision(ctx, req)
	if err != nil || current != revision {
		return out, errors.Join(err, errors.New("fix inputs changed during completion assessment"))
	}
	out.Report = maps.Clone(out.Report)
	out.Report["fix_completion"] = value.Map{"selected_plan_complete": true, "summary": assessed.Report["summary"], "receipt": assessed.NativeEvidence, "revision": revision}
	return out, nil
}

func validateFixCompletion(report value.Map) error {
	if report["complete"] != true || report["selected_plan_complete"] != true || !value.Text(report["summary"]) || len(value.List(report["evidence"])) == 0 {
		return errors.New("fix completion requires an evidenced selected-plan assessment")
	}
	for _, key := range []string{"remaining", "findings", "concerns", "blockers"} {
		raw, exists := report[key]
		if !exists && (key == "concerns" || key == "blockers") {
			continue
		}
		if rows, ok := raw.([]any); !ok || len(rows) != 0 {
			return errors.New("outstanding or malformed fix obligations block completion")
		}
	}
	return nil
}
