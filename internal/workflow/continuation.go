package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

// ContinuationCapture pins the Go-owned inputs consumed by SDK preparation and
// the selected native skill. Only the selected policy/role participates; source
// file locations, unrelated settings and rendered prompts are not retained.
func (w *SDKWorker) ContinuationCapture(ctx context.Context, request Request, contract string) (tasks.Capture, error) {
	executable, err := os.Executable()
	if err != nil {
		return tasks.Capture{}, err
	}
	return w.continuationCapture(ctx, request, contract, executable)
}

// Production always supplies its executable above. Offline SDK fixtures supply
// their explicit runtime resource here, retaining the same byte-level checks.
func (w *SDKWorker) continuationCapture(ctx context.Context, request Request, contract, runtimePath string) (tasks.Capture, error) {
	request, err := ResolveRole(request)
	if err != nil {
		return tasks.Capture{}, err
	}
	execution := w.ExecutionIdentity(request, contract)
	captured := tasks.Capture{Cacheable: value.Text(execution["provider"]) && value.Text(execution["model"]) && value.Text(execution["contract"])}
	if paths := sourcePaths(request); publishedDevelopmentReviewer(request) {
		selected, err := capturePublishedReviewSources(ctx, w.Directory, request)
		if err != nil {
			return captured, err
		}
		captured.Fingerprint = value.MustDigest(value.Map{"source": selected, "source_contract": publishedReviewSourceVersion, "execution": execution})
	} else if paths == nil {
		captured, err = tasks.ContinuationCapture(ctx, w.Directory, execution)
		if err != nil {
			return captured, err
		}
	} else {
		selected, err := tasks.CaptureSelectedSources(ctx, w.Directory, *paths, nil)
		if err != nil {
			return captured, err
		}
		captured.Fingerprint = value.MustDigest(value.Map{"source": selected.Resources, "routes": selected.Routes, "execution": execution})
	}
	options := request.Invocation.Options
	behavior := value.Map{}
	if request.Invocation.Skill != "" {
		settings, err := w.Config.Effective(request.Invocation.Skill, w.Repository, w.Upstream, request.Invocation.Options)
		if err != nil {
			return captured, err
		}
		options = settings.Options
		selected, err := w.Config.Behavior(request.Invocation.Skill, request.BehaviorRole, w.Repository, w.Upstream, request.Invocation.Behavior, request.Invocation.Options)
		if err != nil {
			return captured, err
		}
		behavior = value.Map{"role": selected.Role, "fingerprint": selected.Fingerprint}
	}
	runtime, err := tasks.ResourceContext(ctx, runtimePath)
	if err != nil {
		return captured, err
	}
	setup, err := w.repositorySetup(ctx, request)
	if err != nil {
		return captured, err
	}
	consumed := value.Map{"source_execution": captured.Fingerprint, "request": request, "options": options, "behavior": behavior, "runtime": runtime}
	if setup != nil {
		consumed["repository_setup"] = setup
	}
	if request.development != nil {
		consumed["development_authority"] = request.development.payload()
		consumed["development_policy_clarifications"] = request.developmentClarifications
	}
	if len(request.policyClarifications) > 0 {
		consumed["decision_policy_clarifications"] = request.policyClarifications
	}
	captured.Fingerprint = value.MustDigest(consumed)
	captured.Components = value.Map{"refresh_identity": value.MustDigest(value.Map{"assignment": stageIdentity(request), "execution": execution, "options": options, "behavior": behavior, "runtime": runtime})}
	return captured, nil
}

func (w *SDKWorker) RecordResult(request Request, result agents.Result) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	native, err := value.Object(raw)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return tasks.SaveNativeReceipt(ctx, w.Config.Locations, request.ID, native)
}
func (w *SDKWorker) retainedEvidence(ctx context.Context, request Request, out Outcome) (value.Map, error) {
	if out.Evidence == "" || out.NativeReceipt["taskId"] != out.Evidence || len(out.Original) == 0 {
		return nil, errors.New("completed native task has no original receipt evidence")
	}
	reference, err := tasks.NativeReceiptReference(ctx, w.Config.Locations, request.ID, out.Evidence, out.Original, out.NativeReceipt)
	if err != nil {
		return nil, err
	}
	return reference, w.validateEvidence(ctx, request.ID, reference)
}
func (w *SDKWorker) validateEvidence(ctx context.Context, assignment string, reference value.Map) error {
	output, err := tasks.ValidateNativeReceiptOutput(ctx, w.Config.Locations, assignment, reference)
	if err != nil {
		return err
	}
	report, err := DecodeReport(string(output))
	if err != nil {
		return err
	}
	if report["complete"] != true {
		return errors.New("original native result is incomplete")
	}
	return tasks.ValidateChecklistReport(tasks.CompletionChecklist(), report)
}
