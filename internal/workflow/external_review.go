package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/integrations"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func externalReviewProof(request Request) (integrations.Observation, error) {
	var proof integrations.Observation
	for _, use := range request.integrationOwn {
		if use.Proof.Requirement.Operation != integrations.ReviewOperation {
			continue
		}
		if proof.Identity != "" || use.Role != "reviewer" || request.Role != "reviewer" {
			return proof, errors.New("reviewer leaf requires exactly one external review capability")
		}
		proof = use.Proof
	}
	return proof, nil
}

func externalReviewAssignment(ctx context.Context, d LeafDefinition, request Request) (value.Map, error) {
	proof, err := externalReviewProof(request)
	if err != nil || proof.Identity == "" {
		return nil, err
	}
	if request.integrationBroker == nil || request.lifecycle == nil || d.Store == nil || !value.Text(d.Store.Subject["pr"]) {
		return nil, errors.New("external review requires an observed managed PR and a registered capability")
	}
	pull := request.lifecycle.Pull
	scope := fmt.Sprintf("%s#%d", pull.Repository, pull.Number)
	if proof.Requirement.Scope != scope || !strings.EqualFold(pull.URL, value.String(d.Store.Subject["pr"])) {
		return nil, errors.New("external reviewer scope does not match the observed PR")
	}
	head, err := tasks.Git(ctx, d.Directory, "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != pull.Head {
		return nil, errors.Join(err, errors.New("external reviewer requires a checkout of the exact published head"))
	}
	status, err := tasks.Git(ctx, d.Directory, "status", "--porcelain", "--untracked-files=no")
	if err != nil || len(status) != 0 {
		return nil, errors.Join(err, errors.New("external reviewer cannot assess unpublished tracked changes"))
	}
	if len(request.Invocation.Behavior) > 0 || request.BehaviorRole != "" {
		return nil, errors.New("external reviewer behavior is pinned by its private registration")
	}
	settings, err := d.Config.Effective(request.Invocation.Skill, d.Repository, d.Upstream, request.Invocation.Options)
	if err != nil {
		return nil, err
	}
	contract, err := request.integrationBroker.ReviewContract(ctx, proof, request.Role, request.Invocation.Skill,
		value.String(request.Invocation.Agent["model"]), config.ReasoningEffort(request.Invocation.Agent), settings.Options)
	if err != nil {
		return nil, err
	}
	if err := validateExternalReviewContract(contract); err != nil {
		return nil, err
	}
	execution := value.Map{"provider": "external-plugin", "model": contract.Model, "effort": contract.Effort, "contract": "dk-review-v1", "access": value.Clone(proof)}
	return value.Map{"reviewer": contract.Skill, "version": contract.Version, "model": contract.Model, "effort": contract.Effort,
		"passes": contract.Passes, "scope": scope, "execution": execution,
		"source": value.Map{"head": pull.Head, "base": pull.Base, "target": pull.BaseTip, "pr": d.Store.Subject["pr"], "repository": d.Store.Subject["repository"]}}, nil
}

func validateExternalReviewContract(contract integrations.ReviewContract) error {
	return tasks.NativeContract(value.Map{"schema": 2, "required": true, "skill_version": contract.Version, "passes": contract.Passes})
}

func (w *ManagedWorker) executeExternalReview(ctx context.Context, request Request, captured tasks.Capture, claim value.Map) (Outcome, []byte, error) {
	out := Outcome{ID: request.ID}
	proof, err := externalReviewProof(request)
	if err != nil || proof.Identity == "" || request.integrationBroker == nil {
		return out, nil, errors.Join(err, errors.New("registered external review unavailable"))
	}
	// Use the same global capacity as native reviewers. The parent review
	// scheduler independently enforces the selected serial/parallel limit.
	if sdk, ok := w.Worker.(*SDKWorker); ok {
		owner := nativeCapacityOwner(sdk)
		if activeNativeReservation(ctx, owner) != nil {
			return out, nil, errors.New("external review requires its own capacity reservation")
		}
		release, err := owner.acquire(ctx)
		if err != nil {
			return out, nil, err
		}
		defer release()
	}
	if err := checkDevelopmentStop(ctx, request); err != nil {
		return out, nil, err
	}
	spec, err := w.Spec(ctx, request)
	if err != nil {
		return out, nil, err
	}
	current, err := tasks.CaptureSpec(ctx, spec)
	if err != nil || current.Fingerprint != captured.Fingerprint {
		return out, nil, errors.Join(err, errors.New("external review source changed before dispatch"))
	}
	id := value.String(claim["id"])
	contract := value.Obj(captured.Components["go_external_review"])
	source := value.Obj(contract["source"])
	payload := integrations.ReviewRequest{
		Repository: value.String(source["repository"]), PR: value.String(source["pr"]),
		Dispatch: tasks.ReviewDispatch(captured.Fingerprint, id), Capture: captured.Fingerprint,
		Head: value.String(source["head"]), Base: value.String(source["base"]), Target: value.String(source["target"]),
		Paths: sourcePaths(request), Prompt: request.Invocation.Instructions,
		Options: value.Obj(value.Obj(captured.Components["options"])["configured"]),
	}
	if _, err := payload.Encode(); err != nil {
		return out, nil, err
	}
	first, err := w.Store.AdmitExternalReview(ctx, captured, id)
	if err != nil {
		return out, nil, err
	}
	out.Accepted = true
	// Once intent is durable, an absent, queued or unavailable response can
	// never be replaced by another charge. Keep a specific recovery claim.
	result, err := w.observeExternalReview(ctx, request.integrationBroker, proof, payload, captured, id, first)
	if err != nil {
		return out, nil, errors.Join(err, fmt.Errorf("external review terminal result not established; recover claim %s", id))
	}
	out.Original = []byte(result.Original)
	root := value.Map{"handle": result.Handle, "state": result.State, "output_sha256": value.Hash(out.Original), "receipt": result.Receipt,
		"native_result": value.Map{"kind": "external-review", "handle": result.Handle, "receipt_digest": value.MustDigest(result.Receipt),
			"reviewer": contract["reviewer"], "head": source["head"]}}
	restoreReviewEvidence(&out, root)
	binding, err := tasks.NativeBinding(captured.Components, claim)
	if err != nil {
		return out, nil, err
	}
	binding["availability"], binding["inventory_complete"], binding["tool_observations"] = "available", true, true
	binding["invocation"], binding["passes"] = root, result.Passes
	observations, err := value.Canonical(binding)
	if err != nil {
		return out, nil, err
	}
	if result.State != "completed" {
		return out, observations, errors.New("external reviewer reported a terminal failure")
	}
	out.Report, err = value.Object(out.Original)
	if err != nil || out.Report == nil || out.Report["complete"] != true {
		return out, observations, errors.Join(err, errors.New("external reviewer did not return a complete structured report"))
	}
	if err := tasks.ValidateChecklistReport(request.Checklist, out.Report); err != nil {
		return out, observations, err
	}
	observedClaim := value.Merge(claim, value.Map{"go_external_review": value.Map{"dispatch": payload.Dispatch, "handle": result.Handle}})
	if problem := tasks.AssessNative(captured.Components, observedClaim, out.Original, observations); problem != nil {
		return out, observations, fmt.Errorf("unsupported external review evidence: %s", problem["code"])
	}
	out.Complete = true
	return out, observations, nil
}

func (w *ManagedWorker) observeExternalReview(ctx context.Context, broker *integrations.Broker, proof integrations.Observation,
	payload integrations.ReviewRequest, captured tasks.Capture, id string, first bool) (integrations.ReviewResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		result, err := broker.RunReview(ctx, proof, payload, first)
		if result.Handle != "" {
			saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), recordGrace)
			saveErr := w.Store.ObserveExternalReviewHandle(saveCtx, captured, id, result.Handle)
			stop()
			if saveErr != nil {
				return result, saveErr
			}
		}
		if err != nil || result.Receipt != nil {
			return result, err
		}
		first = false
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return result, ctx.Err()
		case <-timer.C:
		}
	}
}

func restoreReviewEvidence(out *Outcome, root value.Map) {
	out.NativeReceipt = value.Obj(root["receipt"])
	out.NativeEvidence = value.Obj(root["native_result"])
	out.Review = value.Obj(root["review"])
	out.Evidence = value.String(out.NativeReceipt["taskId"])
	if out.NativeEvidence["kind"] == "external-review" {
		out.Evidence = value.String(out.NativeEvidence["handle"])
		out.Review = value.Merge(out.NativeEvidence, value.Map{"provider": "external-plugin", "model": out.NativeReceipt["model"], "version": out.NativeReceipt["version"]})
	}
}
