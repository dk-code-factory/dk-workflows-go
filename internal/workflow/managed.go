package workflow

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

const recordGrace = 5 * time.Second
const livePRFreshnessTimeout = 30 * time.Second
const semanticLeafSkill = "dk-workflows-go:leaf"

type ManagedWorker struct {
	// OriginalComparisons is immutable routing for Go-owned pre-PR reassessment.
	// Ordinary PR leaves retain this worker and its PR-native result subject.
	OriginalComparisons *ManagedWorker
	captureAdmission    func(tasks.Capture) error // private controller pin, before any task mutation
	Worker              Worker
	Store               *tasks.Store
	Spec                func(context.Context, Request) (value.Map, error)
	Start               tasks.StartOptions
	Recovery            *RecoveryState
}

// RecoveryState shares consumption of one explicit recovery request across the
// managed workers participating in a workflow. It is transient, not task state.
type RecoveryState struct {
	once     sync.Once
	slot     chan struct{}
	consumed string
}

var recoveryInit sync.Mutex

func recoveryState(state **RecoveryState) *RecoveryState {
	recoveryInit.Lock()
	defer recoveryInit.Unlock()
	if *state == nil {
		*state = &RecoveryState{}
	}
	return *state
}

func (r *RecoveryState) start(ctx context.Context, store *tasks.Store, captured tasks.Capture, options tasks.StartOptions) (value.Map, error) {
	if err := servicepolicy.BeforeEffect(ctx); err != nil {
		return nil, err
	}
	r.once.Do(func() { r.slot = make(chan struct{}, 1) })
	select {
	case r.slot <- struct{}{}:
		defer func() { <-r.slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if options.Recover == r.consumed {
		options.Recover = ""
	}
	started, err := store.Start(ctx, captured, options)
	// Start validates and replaces the matching claim atomically. The old ID is
	// consumed at that transition, even if subsequent native work fails. Release
	// admission before native execution so shared SDK capacity cannot invert locks.
	if err == nil && options.Recover != "" && started["action"] == "invoke" {
		r.consumed = options.Recover
	}
	return started, err
}

func (w *ManagedWorker) Execute(ctx context.Context, request Request) (Outcome, error) {
	if w.Store == nil || w.Worker == nil || w.Spec == nil {
		return Outcome{}, errors.New("managed leaf requires worker, store and capture definition")
	}
	request, e := bindStageInputs(request)
	if e != nil {
		return Outcome{ID: request.ID}, e
	}
	request, captured, start, e := w.prepare(ctx, request)
	if e != nil {
		return Outcome{ID: request.ID}, e
	}
	if w.captureAdmission != nil {
		if err := w.captureAdmission(captured); err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	manifest, err := w.Store.Read()
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	entry := value.Obj(value.Obj(manifest["entries"])[captured.Key])
	attempts := value.List(entry["attempts"])
	var latest value.Map
	if len(attempts) > 0 {
		latest = value.Obj(attempts[len(attempts)-1])
	}
	// The store can share task keys across workflows. Continuation applies only
	// to attempts admitted by this run; current results may still be reused.
	if tasks.IsContinuation(ctx) {
		continuation := tasks.Continued(ctx)
		start.Retry, start.Recover = continuation.Retry, continuation.Recover
		if start.Run != "" {
			owned := latestRunAttempt(attempts, start.Run)
			start.Retry = start.Retry && owned != nil
			if owned["fingerprint"] == captured.Fingerprint {
				start.Cycle = value.String(owned["cycle"])
			}
		} else if len(attempts) == 0 {
			start.Retry = false
		}
		if claim := value.Obj(entry["claim"]); claim["id"] != start.Recover {
			start.Recover = ""
		}
	}
	if start.Retry && start.OnceIdentity == "" && start.Run != "" && latest["run"] == start.Run &&
		entry["claim"] == nil && entry["result"] != nil && value.Obj(entry["result"])["fingerprint"] != captured.Fingerprint {
		start.RefreshAttempt = value.String(latest["id"])
		if start.RefreshAttempt == "" {
			return Outcome{ID: request.ID}, errors.New("retry refresh lost its original terminal attempt")
		}
		cycle := tasks.Continued(ctx).RefreshCycle
		if cycle == "" {
			cycle = tasks.ID()
		}
		if err := w.Store.ValidateRefresh(captured, cycle); err != nil {
			return Outcome{ID: request.ID}, err
		}
		start.Cycle, start.Retry, start.Refresh = cycle, false, true
	}
	var started value.Map
	if start.Recover != "" {
		started, e = recoveryState(&w.Recovery).start(ctx, w.Store, captured, start)
	} else {
		started, e = w.Store.Start(ctx, captured, start)
	}
	if e != nil {
		return Outcome{}, e
	}
	if started["action"] == "recheck" {
		return w.checkCompletion(ctx, request, captured)
	}
	if started["action"] == "reuse" || started["action"] == "once_complete" {
		manifest, e := w.Store.Read()
		if e != nil {
			return Outcome{}, e
		}
		entry := value.Obj(value.Obj(manifest["entries"])[captured.Key])
		if started["action"] == "reuse" && w.Store.Describe(captured, entry)["reusable"] != true {
			return Outcome{}, errors.New("retained result changed during reuse")
		}
		saved, e := w.Store.Saved(entry)
		if e != nil {
			return Outcome{}, e
		}
		original, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
		if err != nil {
			return Outcome{}, err
		}
		report, err := w.Store.Report(captured.Key, value.Obj(entry["result"]))
		if err != nil {
			return Outcome{}, err
		}
		out := Outcome{ID: request.ID, Complete: true, Reused: true, Report: report, Evidence: value.String(started["result"]), Original: original}
		out.Historical = started["action"] == "once_complete"
		if raw := value.String(value.Obj(saved["native_execution"])["evidence"]); raw != "" {
			b, err := base64.StdEncoding.Strict().DecodeString(raw)
			if err != nil {
				return Outcome{}, err
			}
			native, err := value.Object(b)
			if err != nil {
				return Outcome{}, err
			}
			restoreReviewEvidence(&out, value.Obj(native["invocation"]))
		}
		if request.Validate != nil {
			if err := request.Validate(out.Report); err != nil {
				return Outcome{}, err
			}
		}
		return out, nil
	}
	if started["action"] != "invoke" {
		return Outcome{ID: request.ID}, fmt.Errorf("retained work requires explicit recovery: %s", w.Store.Manifest())
	}
	claim := value.Obj(started["claim"])
	if admitted, ok := ctx.Value(nativeAdmissionKey{}).(func(context.Context, tasks.Capture, string) error); ok {
		if err := admitted(ctx, captured, value.String(claim["id"])); err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	// A candidate can only affect capture preparation. Store.Start has now
	// independently admitted the exact refresh under its original locked limits.
	request.sourceReassessment, request.sourceReassessmentChanged = false, false
	if request.editAllowed {
		request.implementation = &implementationSession{store: w.Store, capture: captured, claim: value.String(claim["id"]), baseline: request.editBaseline}
		request.implementation.ownedReads = map[string]bool{}
		for path := range value.Obj(request.editBaseline["owned_reads"]) {
			request.implementation.ownedReads[path] = true
		}
	}
	var result Outcome
	var workErr error
	var observations []byte
	if value.Obj(captured.Components["go_external_review"]) != nil {
		result, observations, workErr = w.executeExternalReview(ctx, request, captured, claim)
		if result.Accepted && result.NativeReceipt == nil {
			// Keep the original active claim. Explicit continuation will
			// observe the same admission without another launch.
			return result, workErr
		}
	} else {
		result, workErr = w.Worker.Execute(context.WithValue(ctx, managedCompletionKey{}, true), request)
	}
	result.Historical = request.ReviewerPhase != ""
	if stopErr := checkDevelopmentStop(ctx, request); stopErr != nil {
		result.Complete = false
		workErr = joinObservedFailure(workErr, stopErr)
	}
	if workErr == nil && result.Complete && request.Validate != nil {
		workErr = request.Validate(result.Report)
	}
	if result.Accepted && len(observations) == 0 && !value.Text(result.NativeReceipt["taskId"]) {
		return result, errors.Join(workErr, errors.New("accepted native work has no terminal receipt; original claim retained"))
	}
	// Capture again after native work. A concurrent change keeps the original
	// claim and output available for explicit recovery, rather than accepting it.
	// An active PR needs multiple live observations under its own deadline.
	// Keep local receipt storage on the separate cancellation grace.
	captureParent, captureTimeout := context.WithoutCancel(ctx), recordGrace
	livePR := value.Text(w.Store.Subject["pr"]) && ctx.Err() == nil
	if livePR {
		captureParent, captureTimeout = ctx, livePRFreshnessTimeout
	}
	captureCtx, captureCancel := context.WithTimeout(captureParent, captureTimeout)
	defer captureCancel()
	if (livePR && request.Role == "reviewer") || ctx.Err() != nil {
		captureCtx = context.WithValue(captureCtx, nativeReuseOnlyKey{}, true)
	}
	current, e := w.Spec(captureCtx, request)
	if e != nil {
		return w.stale(ctx, captured, claim, result, errors.Join(workErr, e, captureCtx.Err()))
	}
	fresh, e := w.captureAssignment(captureCtx, request, current)
	e = errors.Join(e, captureCtx.Err())
	captureCancel()
	if e != nil {
		return w.stale(ctx, captured, claim, result, errors.Join(workErr, e))
	}
	if fresh.Fingerprint != captured.Fingerprint || fresh.Cacheable != captured.Cacheable {
		return w.stale(ctx, captured, claim, result, errors.Join(workErr, errors.New("task inputs changed during native execution; original claim retained")))
	}
	report := result.Report
	if report == nil {
		report = value.Map{"complete": false, "findings": []any{}, "evidence": []any{}}
	}
	status := "incomplete"
	if workErr != nil {
		status = "failed"
		report = value.Merge(report, value.Map{"complete": false})
	} else if result.Complete {
		status = "complete"
	}
	// Cancellation must still record a terminal outcome. The storage grace is
	// bounded and never resumes or replays native work.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordGrace)
	defer cancel()
	if len(observations) == 0 && result.NativeReceipt != nil && value.Text(result.NativeReceipt["taskId"]) && result.Evidence == result.NativeReceipt["taskId"] {
		binding, e := tasks.NativeBinding(fresh.Components, claim)
		if e == nil {
			binding["availability"], binding["tool_observations"], binding["passes"] = "available", false, []any{}
			binding["sdk_result"] = 1
			state := "failed"
			if value.Obj(result.NativeReceipt["cost"])["status"] == "completed" {
				state = "completed"
			}
			reference, receiptErr := w.Store.PrimaryReceiptReference(recordCtx, fresh, result.Original, result.NativeReceipt)
			if receiptErr == nil {
				result.NativeEvidence = reference
			}
			root := value.Map{"handle": result.NativeReceipt["taskId"], "state": state, "output_sha256": value.Hash(result.Original), "receipt": result.NativeReceipt, "native_result": reference}
			if receiptErr == nil && request.Role == "reviewer" && request.lifecycle != nil {
				root["review"] = value.Map{"kind": "native", "provider": result.NativeReceipt["provider"], "agent": result.NativeReceipt["agent"],
					"reviewer": request.Invocation.Skill, "handle": result.NativeReceipt["taskId"], "head": request.lifecycle.Pull.Head}
				result.Review = value.Obj(root["review"])
			}
			binding["invocation"] = root
			observations, e = value.Canonical(binding)
			if e != nil {
				return result, errors.Join(workErr, e)
			}
		}
	}
	finished, e := w.Store.FinishNative(recordCtx, fresh, value.String(claim["id"]), result.Original, report, status, observations)
	if e != nil {
		return result, errors.Join(workErr, e)
	}
	if finished["status"] != "complete" {
		result.Complete = false
		if result.Report != nil {
			result.Report = value.Merge(result.Report, value.Map{"complete": false})
		}
	}
	return result, workErr
}

func (w *ManagedWorker) stale(ctx context.Context, captured tasks.Capture, claim value.Map, result Outcome, cause error) (Outcome, error) {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordGrace)
	defer cancel()
	err := w.Store.RetainStale(recordCtx, captured, value.String(claim["id"]), result.Original, result.Report, result.NativeReceipt)
	result.Complete, result.State = false, "blocked"
	result.Report = value.Merge(result.Report, value.Map{"complete": false, "freshness": "needs-refresh"})
	return result, errors.Join(cause, err)
}

// prepare is shared by execution and lifecycle capture so scheduled task IDs
// and the consumed assignment are identical at both admission boundaries.
func (w *ManagedWorker) prepare(ctx context.Context, request Request) (Request, tasks.Capture, tasks.StartOptions, error) {
	request, err := ResolveRole(request)
	start := w.Start
	if err != nil {
		return request, tasks.Capture{}, start, err
	}
	request, err = w.prepareSourceReassessment(ctx, request)
	if err != nil {
		return request, tasks.Capture{}, start, err
	}
	if request.ReviewerPhase != "" {
		if start.Run == "" {
			return request, tasks.Capture{}, start, errors.New("scheduled reviewers require --run for retained phase completion")
		}
		suffix := "/run/" + value.MustDigest(start.Run)
		if !strings.HasSuffix(request.ID, suffix) {
			request.ID += suffix
		}
	}
	if err := w.Store.Initialize(ctx); err != nil {
		return request, tasks.Capture{}, start, err
	}
	spec, err := w.Spec(ctx, request)
	if err != nil {
		return request, tasks.Capture{}, start, err
	}
	if inputs, exists := spec["go_prepared_inputs"]; exists {
		prepared := value.Obj(inputs)
		if prepared == nil {
			return request, tasks.Capture{}, start, errors.New("managed preparation requires an input object")
		}
		// Definition enrichment must reach the actual worker, not only its
		// capture. Subsequent acceptance compares this prepared assignment.
		request.Inputs = prepared
	}
	if delivery, ok := spec["go_prepared_decision_delivery"].(*decisionAssignmentDelivery); ok {
		request.decisionDelivery = delivery
		request.decisionQuery = value.Obj(spec["go_prepared_decision_query"])
		request = request.withControllerEvidence("repository_decisions", request.Inputs["repository_decisions"])
	}
	if raw, exists := spec["go_source_paths"]; exists {
		paths, err := stringSelection(raw)
		if err != nil {
			return request, tasks.Capture{}, start, err
		}
		request.sourceFiles = map[string]bool{}
		for _, path := range *paths {
			request.sourceFiles[path] = true
		}
	}
	request.Checklist = value.Obj(spec["go_checklist"])
	if schema := value.Obj(spec["go_development_output_schema"]); schema != nil {
		request.nativeOutputSchema = schema
	}
	request.editAllowed = spec["go_source_write"] == true
	request.editBaseline = value.Obj(spec["go_edit_baseline"])
	captured, err := w.captureAssignment(ctx, request, spec)
	if err != nil {
		return request, captured, start, err
	}
	if request.ReviewerPhase != "" {
		start.OnceIdentity = value.String(spec["go_reviewer_identity"])
		if start.OnceIdentity == "" {
			return request, captured, start, errors.New("scheduled reviewer capture requires governing assignment identity")
		}
	}
	if identity := value.String(spec["go_applied_implementation_identity"]); identity != "" {
		start.OnceIdentity = identity
	}
	return request, captured, start, nil
}
func (w *ManagedWorker) capture(ctx context.Context, request Request) (tasks.Capture, string, error) {
	_, c, start, err := w.prepare(ctx, request)
	return c, start.OnceIdentity, err
}

// checkCheckpoint is deliberately deterministic: original bytes/receipts and
// authorization/allowances are validated before decision preparation can launch.
type nativeAdmissionKey struct{}

func (w *ManagedWorker) checkCheckpoint(ctx context.Context, row value.Map) (value.Map, error) {
	key := value.String(value.Obj(row["consumed"])["managed_key"])
	if key == "" {
		return nil, errors.New("missing managed checkpoint identity")
	}
	if row["state"] == "succeeded" {
		return nil, w.validateCheckpoint(row, nil, value.String(value.Obj(row["consumed"])["once_identity"]))
	}
	if row["state"] == "blocked" && row["native_claim"] == nil && row["native_before"] != nil {
		reference, err := w.Store.AdmissionReference(key)
		if err != nil {
			return nil, err
		}
		if value.Equal(reference, row["native_before"]) {
			return value.Map{"kind": "unstarted", "authorization": row["authorization"]}, nil
		}
	}
	if row["state"] == "blocked" {
		checks, err := w.Store.Completion(key)
		if err != nil {
			return nil, err
		}
		if checks != nil {
			if checks["outcome"] != "pending" && checks["outcome"] != "complete" {
				return nil, errors.New("completion check requires reconciliation or exhausted its allowance")
			}
			saved, result, err := w.Store.TerminalAttempt(key, value.String(row["native_claim"]))
			if err != nil {
				return nil, err
			}
			return value.Map{"kind": "terminal", "saved": saved, "reference": result, "claim": row["native_claim"], "completion": true}, nil
		}
	}
	if row["state"] == "running" || row["state"] == "interrupted" {
		marker := value.String(row["native_claim"])
		reference, err := w.Store.AdmissionReference(key)
		if err != nil {
			return nil, err
		}
		if marker == "" && row["native_before"] != nil && value.Equal(reference, row["native_before"]) {
			authorization := value.Obj(row["authorization"])
			if recover := tasks.Continued(ctx).Recover; recover != "" && recover != authorization["recover"] {
				return nil, errors.New("recovery id is not active")
			}
			return value.Map{"kind": "unstarted", "authorization": authorization}, nil
		}
		if marker == "" {
			m, err := w.Store.Read()
			if err != nil {
				return nil, err
			}
			entry := value.Obj(value.Obj(m["entries"])[key])
			if value.Obj(entry["claim"]) == nil {
				return nil, errors.New("native admission evidence changed; reconcile retained state")
			}
		}
		if marker != "" {
			saved, result, err := w.Store.TerminalAttempt(key, marker)
			if err == nil {
				if recover := tasks.Continued(ctx).Recover; recover != "" && recover != marker {
					return nil, errors.New("recovery id is not active")
				}
				return value.Map{"kind": "terminal", "saved": saved, "reference": result, "claim": marker, "completion": true}, nil
			}
			// If the owned claim remains active, only its explicit recovery can
			// proceed. A missing entry/result never proves that work did not start.
			m, readErr := w.Store.Read()
			if readErr != nil {
				return nil, readErr
			}
			entry := value.Obj(value.Obj(m["entries"])[key])
			if value.Obj(entry["claim"])["id"] != marker {
				return nil, err
			}
		}
	}
	start := w.Start
	c := tasks.Continued(ctx)
	start.Retry, start.Recover = c.Retry, c.Recover
	manifest, err := w.Store.Read()
	if err != nil {
		return nil, err
	}
	attempts := value.List(value.Obj(value.Obj(manifest["entries"])[key])["attempts"])
	if owned := latestRunAttempt(attempts, start.Run); owned != nil {
		start.Cycle = value.String(owned["cycle"])
	}
	return nil, w.Store.CheckContinuation(key, start)
}

func latestRunAttempt(attempts []any, run string) value.Map {
	for i := len(attempts) - 1; i >= 0; i-- {
		if attempt := value.Obj(attempts[i]); attempt["run"] == run {
			return attempt
		}
	}
	return nil
}

func restoredTerminal(saved value.Map, id string) (Outcome, error) {
	original, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
	if err != nil {
		return Outcome{ID: id}, err
	}
	out := Outcome{ID: id, Complete: saved["status"] == "complete", Report: value.Obj(saved["normalized"]), Original: original, Reused: true, Historical: true}
	if encoded := value.String(value.Obj(saved["native_execution"])["evidence"]); encoded != "" {
		raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil {
			return out, err
		}
		native, err := value.Object(raw)
		if err != nil {
			return out, err
		}
		restoreReviewEvidence(&out, value.Obj(native["invocation"]))
	}
	return out, nil
}
func (w *ManagedWorker) validateCheckpoint(row value.Map, current *tasks.Capture, onceIdentity string) error {
	key := value.String(value.Obj(row["consumed"])["managed_key"])
	if err := w.Store.ValidateOriginal(key, value.Obj(row["native_result"]), value.String(value.Obj(row["consumed"])["completion_contract"])); err != nil {
		return err
	}
	m, err := w.Store.Read()
	if err != nil {
		return err
	}
	entry := value.Obj(value.Obj(m["entries"])[key])
	if entry == nil {
		return errors.New("missing retained managed task")
	}
	if !value.Equal(entry["result"], row["native_result"]) {
		return errors.New("original managed result reference changed")
	}
	if onceIdentity != "" {
		marker := value.Obj(entry["go_reviewer_phase"])
		if marker["run"] != w.Start.Run || marker["identity"] != onceIdentity || current != nil && current.Key != key {
			return errors.New("historical assignment changed")
		}
		return nil
	}
	components := value.Obj(entry["components"])
	if components == nil {
		return errors.New("missing original managed capture")
	}
	capture := tasks.Capture{Key: key, Subject: w.Store.Subject, Components: components, Fingerprint: value.MustDigest(components), Cacheable: true}
	if current != nil {
		capture = *current
	}
	described := w.Store.Describe(capture, entry)
	if described["reusable"] != true {
		return fmt.Errorf("completed managed task is not eligible for reuse: %s", value.String(described["reason"]))
	}
	return nil
}
func (w *ManagedWorker) resultReference(c tasks.Capture) (value.Map, error) {
	m, err := w.Store.Read()
	if err != nil {
		return nil, err
	}
	entry := value.Obj(value.Obj(m["entries"])[c.Key])
	return value.Obj(entry["result"]), nil
}

// LeafDefinition persists immutable input bytes addressed by their digest. It
// never mutates the upstream manifest layout or uses an interpreter for capture.
type LeafDefinition struct {
	Store                           *tasks.Store
	Config                          config.Loader
	Repository, Upstream, Directory string
	ReadOnly                        bool
	// Execution captures the resolved provider/model and a caller assertion
	// covering every external runtime/profile/plugin/tool/callback input. Without
	// an explicit model and execution identity, results cannot be reused.
	Execution func(Request) (value.Map, error)
	Refresh   func(context.Context, Request) (Request, error)
}

func (d LeafDefinition) Spec(ctx context.Context, request Request) (value.Map, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return d.spec(ctx, request, executable)
}

// In-memory fixtures may supply their explicit runtime resource. Production
// capture always binds the executable selected by Spec above.
func (d LeafDefinition) spec(ctx context.Context, request Request, executable string) (value.Map, error) {
	request, err := ResolveRole(request)
	if err != nil {
		return nil, err
	}
	if completed, err := completedFixImplementation(ctx, request, d.Store); err != nil {
		return nil, err
	} else if completed {
		d.ReadOnly = true
	}
	request.Inputs = value.Merge(request.Inputs, value.Map{})
	if d.Refresh != nil {
		expected := value.String(value.Obj(request.Inputs["repository_decisions"])["selection_fingerprint"])
		var err error
		fresh, refreshErr := d.Refresh(ctx, request)
		err = refreshErr
		if err != nil {
			return nil, err
		}
		if expected != "" && expected != value.String(value.Obj(fresh.Inputs["repository_decisions"])["selection_fingerprint"]) {
			return nil, errors.New("repository decisions changed since assignment selection; preserve current claims and select again")
		}
		before, after := value.Merge(request.Inputs, value.Map{}), value.Merge(fresh.Inputs, value.Map{})
		if _, selected := before["repository_decisions"]; !selected {
			// Direct managed callers can receive their initial decision handoff
			// during preparation. Once selected, even an empty handoff is pinned.
			delete(after, "repository_decisions")
		}
		if _, selected := before["repository_setup"]; !selected {
			delete(after, "repository_setup")
		}
		if !value.Equal(before, after) {
			return nil, errors.New("consumed evidence changed since assignment preparation; stage needs-refresh")
		}
		request = fresh
	}
	if !d.ReadOnly && request.Role != "implementation" {
		// Reviewers retain ordinary read-only captures even in an edit-capable workflow.
		d.ReadOnly = true
	}
	external, err := externalReviewAssignment(ctx, d, request)
	if err != nil {
		return nil, err
	}
	execution := value.Map{}
	if external != nil {
		execution = value.Obj(external["execution"])
	} else if d.Execution != nil {
		var e error
		execution, e = d.Execution(request)
		if e != nil {
			return nil, e
		}
	}
	var outputSchema value.Map
	var outputVersion string
	if structuredDevelopmentAssessment(request) || execution["development_assessment_output"] != nil {
		if external != nil || !d.ReadOnly || d.Store.Subject["subject_kind"] != "repository" || d.Store.Subject["pr"] != nil ||
			!structuredDevelopmentAssessment(request) || execution["provider"] != string(agents.Claude) ||
			execution["development_assessment_output"] != tasks.StructuredDevelopmentAssessmentVersion {
			return nil, errors.New("structured development assessment requires its native managed repository reviewer")
		}
		outputVersion = tasks.StructuredDevelopmentAssessmentVersion
		outputSchema = developmentAssessmentOutputSchema()
		if serviceIssue(ctx) {
			investigationSchema(outputSchema)
		}
		execution = value.Merge(execution, value.Map{"development_assessment_schema_sha256": value.MustDigest(outputSchema)})
	}
	if developmentComparisonPart(request) != "" && !request.retainedCompletionCheck && execution["development_comparison_output"] != tasks.StructuredComparisonPartVersion {
		return nil, errors.New("managed comparison part requires its pinned structured SDK contract")
	}
	if version := value.String(execution["development_comparison_output"]); version == tasks.StructuredDevelopmentComparisonVersion || version == tasks.StructuredComparisonPartVersion {
		provider := agents.Provider(value.String(execution["provider"]))
		part := version == tasks.StructuredComparisonPartVersion
		if external != nil || request.retainedCompletionCheck ||
			part && (developmentComparisonPart(request) == "" || provider != agents.Claude && provider != agents.Codex) ||
			!part && (provider != agents.Claude || !boundedDevelopmentComparison(request)) {
			return nil, errors.New("structured comparison requires its bounded managed comparison assignment")
		}
		if request.optionChecklist != "" && (provider != agents.Claude || developmentComparisonPart(request) != comparisonOptionsPart || !validComparisonChecklistMode(request.optionChecklist)) {
			return nil, errors.New("compact comparison checklist requires a managed Claude option assignment")
		}
		outputVersion = version
		outputSchema, err = developmentComparisonOutputSchema(request)
		if err != nil {
			return nil, err
		}
		execution = value.Merge(execution, value.Map{"development_comparison_schema_sha256": value.MustDigest(outputSchema)})
	}
	if execution["initial_development_output"] == tasks.StructuredInitialDevelopmentVersion {
		if outputSchema != nil || external != nil || d.ReadOnly || d.Store.Subject["pr"] != nil ||
			execution["provider"] != string(agents.Claude) || !boundedInitialDevelopmentImplementation(request) {
			return nil, errors.New("structured implementation requires the bounded Claude initial draft assignment")
		}
		outputVersion = tasks.StructuredInitialDevelopmentVersion
		outputSchema = initialDevelopmentOutputSchema()
		execution = value.Merge(execution, value.Map{"initial_development_schema_sha256": value.MustDigest(outputSchema)})
	}
	if version := value.String(execution["commit_assessment_output"]); request.ciCommitReview && !request.retainedCompletionCheck ||
		version == tasks.StructuredCommitAssessmentVersion || version == tasks.StructuredCIRepairCommitAssessmentVersion {
		expected := tasks.StructuredCommitAssessmentVersion
		if request.ciCommitReview {
			expected = tasks.StructuredCIRepairCommitAssessmentVersion
		}
		if outputSchema != nil || external != nil || !d.ReadOnly ||
			execution["provider"] != string(agents.Claude) || !boundedCommitAssessment(request) || version != expected ||
			request.ciCommitReview && (!ciRepairCommitReviewer(request) || !value.Text(d.Store.Subject["pr"])) {
			return nil, errors.New("structured commit assessment requires a bounded Claude commit reviewer")
		}
		outputVersion = version
		outputSchema = commitAssessmentOutputSchema()
		execution = value.Merge(execution, value.Map{"commit_assessment_schema_sha256": value.MustDigest(outputSchema)})
	}
	if execution["published_development_review_output"] == tasks.StructuredPublishedDevelopmentReviewVersion {
		if outputSchema != nil || external != nil || !d.ReadOnly || !value.Text(d.Store.Subject["pr"]) ||
			execution["provider"] != string(agents.Claude) || !publishedDevelopmentReviewer(request) || request.retainedCompletionCheck {
			return nil, errors.New("structured development review requires the captured read-only published PR assignment")
		}
		outputVersion = tasks.StructuredPublishedDevelopmentReviewVersion
		outputSchema = publishedDevelopmentReviewOutputSchema(request)
		execution = value.Merge(execution, value.Map{"published_development_review_schema_sha256": value.MustDigest(outputSchema)})
	}
	if (request.ciDiagnosisContract != "" && !request.retainedCompletionCheck) || execution["ci_diagnosis_output"] != nil {
		contract, provider := request.ciDiagnosisContract, execution["provider"]
		if outputSchema != nil || external != nil || !d.ReadOnly || !value.Text(d.Store.Subject["pr"]) || request.retainedCompletionCheck ||
			!ciRepairDiagnosis(request) || execution["ci_diagnosis_output"] != contract {
			return nil, errors.New("CI diagnosis requires the captured read-only native PR assignment")
		}
		switch {
		case contract == tasks.StructuredCIRepairDiagnosisVersion && provider == string(agents.Claude):
			outputSchema, err = ciDiagnosisOutputSchema(request)
			if err != nil {
				return nil, err
			}
			outputVersion = tasks.StructuredCIRepairDiagnosisVersion
			execution = value.Merge(execution, value.Map{"ci_diagnosis_schema_sha256": value.MustDigest(outputSchema)})
		case contract == ciDiagnosisRawVersion && provider == string(agents.Codex):
			// Keep the original raw report and its ordinary native receipt.
		default:
			return nil, errors.New("CI diagnosis contract does not match the captured provider")
		}
	}
	if (request.structuredCIRepairImplementation && !request.retainedCompletionCheck) || execution["ci_repair_implementation_output"] != nil {
		if outputSchema != nil || external != nil || d.ReadOnly || !value.Text(d.Store.Subject["pr"]) ||
			execution["provider"] != string(agents.Claude) || !ciRepairImplementation(request) ||
			execution["ci_repair_implementation_output"] != tasks.StructuredCIRepairImplementationVersion {
			return nil, errors.New("structured CI repair requires the captured native PR implementation")
		}
		outputVersion = tasks.StructuredCIRepairImplementationVersion
		outputSchema = ciRepairImplementationOutputSchema()
		execution = value.Merge(execution, value.Map{"ci_repair_implementation_schema_sha256": value.MustDigest(outputSchema)})
	}
	if (request.rawCIRepairImplementation && !request.retainedCompletionCheck) || execution["ci_repair_implementation_guidance"] != nil {
		if outputSchema != nil || external != nil || d.ReadOnly || !value.Text(d.Store.Subject["pr"]) ||
			!request.rawCIRepairImplementation || !ciRepairImplementation(request) ||
			execution["provider"] != string(agents.Codex) || execution["ci_repair_implementation_guidance"] != ciRepairRawImplementationVersion {
			return nil, errors.New("raw CI repair requires the captured native Codex PR implementation")
		}
	}
	cacheable := value.Text(execution["provider"]) && value.Text(execution["model"]) && value.Text(execution["contract"])
	settings := value.Map{}
	behavior := value.Map{}
	if request.Invocation.Skill != "" {
		selected, e := d.Config.Effective(request.Invocation.Skill, d.Repository, d.Upstream, request.Invocation.Options)
		if e != nil {
			return nil, e
		}
		settings = selected.Options
		if external == nil {
			selectedBehavior, e := d.Config.Behavior(request.Invocation.Skill, request.BehaviorRole, d.Repository, d.Upstream, request.Invocation.Behavior, request.Invocation.Options)
			if e != nil {
				return nil, e
			}
			behavior = value.Map{"role": selectedBehavior.Role, "fingerprint": selectedBehavior.Fingerprint}
		}
	}
	var resources, routes value.Map
	var scopedFiles []string
	var hasIgnored bool
	var e error
	if publishedDevelopmentReviewer(request) {
		resources, e = capturePublishedReviewSources(ctx, d.Directory, request)
		routes = value.Map{}
		scopedFiles = slices.Sorted(maps.Keys(resources))
	} else {
		resources, routes, scopedFiles, hasIgnored, e = d.captureLeafWorktreeSources(ctx, request, external, cacheable)
		cacheable = cacheable && !hasIgnored
	}
	if e != nil {
		return nil, e
	}
	var editBaseline value.Map
	if !d.ReadOnly {
		resources, routes, editBaseline, e = d.projectImplementationSources(ctx, request, resources, routes)
		if e != nil {
			return nil, e
		}
	}
	invocation := value.Map{"skill": request.Invocation.Skill, "instructions": request.Invocation.Instructions, "options": request.Invocation.Options, "agent": request.Invocation.Agent, "behavior": request.Invocation.Behavior, "required": request.Invocation.Required}
	if request.Invocation.Schedule != "" {
		invocation["schedule"] = request.Invocation.Schedule
	}
	if len(request.Invocation.Integrations) > 0 {
		invocation["integrations"] = request.Invocation.Integrations
	}
	payload := value.Map{"request": value.Map{"id": request.ID, "invocation": invocation, "inputs": request.Inputs, "role": request.Role, "contract": request.Contract}, "configured": settings, "selected_behavior": behavior, "source_files": resources, "execution": execution, "uncaptured_ignored_inputs": hasIgnored}
	if !d.ReadOnly {
		payload["source_write_contract"] = "source-effects-v1"
	}
	if request.development != nil {
		authority := request.development.payload()
		// The complete current comparison proof is already a captured semantic
		// input. Its duplicate digest is not an immutable permission profile:
		// explicit refresh may replace that evidence, never original authority.
		if value.MustDigest(request.Inputs["development_alternatives"]) != authority["alternatives_evidence"] {
			return nil, errors.New("original development proof differs from captured semantic input")
		}
		delete(authority, "alternatives_evidence")
		payload["development_authority"] = authority
		payload["development_policy_clarifications"] = request.developmentClarifications
	}
	if len(request.policyClarifications) > 0 {
		payload["decision_policy_clarifications"] = request.policyClarifications
	}
	if request.Binding != nil {
		value.Obj(payload["request"])["binding"] = request.Binding
	}
	if sourcePaths(request) != nil {
		payload["source_routes"] = routes
	}
	b, e := value.Canonical(payload)
	if e != nil {
		return nil, e
	}
	snapshot := filepath.Join(d.Store.Root, "inputs", value.Hash(b)+".json")
	if e = d.Store.Initialize(ctx); e != nil {
		return nil, e
	}
	if previous, e := os.ReadFile(snapshot); e == nil {
		if string(previous) != string(b) {
			return nil, errors.New("immutable input snapshot collision")
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	} else if e = storage.Atomic(snapshot, b); e != nil {
		return nil, e
	}
	identity := request.Invocation.Skill
	if identity == "" {
		identity = semanticLeafSkill
	}
	instructions := request.Invocation.Instructions
	if !value.Text(instructions) {
		instructions = "Perform the assigned semantic leaf using the captured options and source evidence"
	}
	spec := value.Map{"repository": d.Store.Subject["repository"], "pr": d.Store.Subject["pr"], "task": value.Map{"id": request.ID, "instructions": instructions}, "skill": value.Map{"identity": identity, "resources": value.Map{"go_runtime": executable}}, "instructions": value.Map{}, "inputs": value.Map{"assignment": snapshot}, "options": value.Map{"invocation": invocation, "configured": settings}, "cacheable": cacheable, "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": true, "skill_version": "go-leaf-0.1.0", "passes": []any{}}}
	if external != nil {
		spec["go_external_review"] = external
		spec["native_review"] = value.Map{"schema": 2, "required": true, "skill_version": external["version"], "passes": external["passes"]}
	}
	if outputSchema != nil {
		spec["go_development_output_schema"] = outputSchema
		value.Obj(spec["native_review"])["skill_version"] = outputVersion
	}
	if d.Store.Subject["subject_kind"] == "repository" {
		spec["subject_kind"] = "repository"
		delete(spec, "pr")
	}
	spec["go_prepared_inputs"] = request.Inputs
	if request.decisionDelivery != nil {
		spec["go_prepared_decision_delivery"] = request.decisionDelivery
		spec["go_prepared_decision_query"] = request.decisionQuery
	}
	if !d.ReadOnly {
		spec["go_source_write"], spec["go_edit_baseline"] = true, editBaseline
	}
	spec["go_checklist"] = tasks.CompletionChecklist()
	if sourcePaths(request) != nil || publishedDevelopmentReviewer(request) {
		paths := make([]any, 0, len(scopedFiles))
		for _, path := range scopedFiles {
			paths = append(paths, path)
		}
		spec["go_source_paths"] = paths
	}
	appliedImplementation := ctx.Value(fixRefreshKey{}) == true && request.Role == "implementation" && request.development != nil && request.commitController == nil
	if request.ReviewerPhase != "" || appliedImplementation {
		runtime, err := tasks.Resource(executable)
		if err != nil {
			return nil, err
		}
		// Dynamic source and predecessor reports deliberately do not govern the
		// once-per-run obligation. All other assignment inputs remain pinned.
		inputs := value.Merge(request.Inputs, value.Map{})
		for _, key := range []string{"previous", "tasks", "run_start", "review_context", "head", "base", "target"} {
			delete(inputs, key)
		}
		if selected := inputs["repository_decisions"]; selected != nil {
			// Automatic source expansion changes query fingerprints, not the
			// historical phase's selected commitments, knowledge or proofs.
			inputs["repository_decisions"] = decisionSelectionContents(selected)
		}
		assignment := value.Map{"invocation": invocation, "configured": settings, "behavior": behavior, "execution": execution, "runtime": runtime, "inputs": inputs, "phase": request.ReviewerPhase, "role": request.Role, "contract": request.Contract}
		if request.Binding != nil {
			assignment["binding"] = request.Binding
		}
		if appliedImplementation {
			// Completed source actions remain historical obligations while
			// ordinary reviewers refresh. Original authority, selected decisions,
			// execution controls and the semantic assignment still govern reuse.
			assignment["authority"] = payload["development_authority"]
			assignment["clarifications"] = payload["development_policy_clarifications"]
			assignment["decision_clarifications"] = payload["decision_policy_clarifications"]
			spec["go_applied_implementation_identity"] = value.MustDigest(assignment)
		} else {
			spec["go_reviewer_identity"] = value.MustDigest(assignment)
		}
	}
	return spec, nil
}

func (d LeafDefinition) captureLeafWorktreeSources(ctx context.Context, request Request, external value.Map, cacheable bool) (value.Map, value.Map, []string, bool, error) {
	args := []string{"ls-files", "-z", "--cached"}
	if external == nil {
		args = append(args, "--others", "--exclude-standard")
	}
	files, e := tasks.Git(ctx, d.Directory, args...)
	if e != nil {
		return nil, nil, nil, false, e
	}
	// Repository read tools can inspect ignored files too. Their content is not
	// part of the source capture below; conservatively refuse cache reuse rather
	// than read potentially secret/generated ignored inputs into retained state.
	hasIgnored := false
	if external == nil {
		ignored, e := tasks.Git(ctx, d.Directory, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
		if e != nil {
			return nil, nil, nil, false, e
		}
		hasIgnored = len(ignored) != 0
	}
	if cacheable && !hasIgnored && external == nil {
		// Git may skip an unreadable untracked directory with only a warning.
		// Establish traversal ourselves before declaring the capture complete.
		if e = filepath.WalkDir(d.Directory, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Name() == ".git" && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}); e != nil {
			return nil, nil, nil, false, e
		}
	}
	resources := value.Map{}
	routes := value.Map{}
	var scopedFiles []string
	capturer := tasks.NewResourceCapturer(ctx)
	names := strings.Split(string(files), "\x00")
	if paths := sourcePaths(request); paths != nil {
		selected, err := tasks.CaptureSelectedSources(ctx, d.Directory, *paths, names)
		if err != nil {
			return nil, nil, nil, false, err
		}
		resources, routes, scopedFiles = selected.Resources, selected.Routes, selected.Files
		names = nil
	}
	for _, name := range names {
		if name == "" {
			continue
		}
		if !utf8.ValidString(name) {
			return nil, nil, nil, false, errors.New("source filename must be valid UTF-8")
		}
		full := filepath.Join(d.Directory, name)
		resource, e := capturer.Capture(full)
		if tasks.IsMissingResourceRoot(full, e) {
			resource = value.Map{"kind": "missing"}
			e = nil
		}
		if e != nil {
			return nil, nil, nil, false, e
		}
		resources[name] = resource
	}
	return resources, routes, scopedFiles, hasIgnored, nil
}

// This is evidence preparation, not refresh authority. In particular it cannot
// replace an unfinished claim or authorize a worker; ValidateRefresh and Start
// still compare governing controls and charge the original retained allowances.
func (w *ManagedWorker) prepareSourceReassessment(ctx context.Context, r Request) (Request, error) {
	r.sourceReassessment, r.sourceReassessmentChanged = false, false
	if r.Role != "implementation" || r.implementation != nil || !(w.Start.Retry || tasks.Continued(ctx).Retry) {
		return r, nil
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	skill := r.Invocation.Skill
	if skill == "" {
		skill = "dk-workflows-go:leaf"
	}
	key := tasks.Key(w.Store.Subject, r.ID, skill, nil)
	manifest, err := w.Store.Read()
	if err != nil {
		return r, err
	}
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	if entry["claim"] != nil || entry["invalidated"] != nil || entry["checklist"] != nil || entry["go_reviewer_phase"] != nil || entry["result"] == nil {
		return r, nil
	}
	saved, err := w.Store.Saved(entry)
	if err != nil {
		return r, err
	}
	old := tasks.Capture{Key: key, Subject: w.Store.Subject, Components: value.Obj(entry["components"]), Fingerprint: value.String(saved["fingerprint"]), Cacheable: true}
	if w.Store.Describe(old, entry)["reusable"] == true {
		r.sourceReassessment = true
		assignment, err := w.Store.CapturedAssignment(old)
		if err != nil {
			return r, err
		}
		originalInputs := value.Merge(value.Obj(value.Obj(assignment["request"])["inputs"]), value.Map{})
		currentInputs := value.Merge(r.Inputs, value.Map{})
		for _, key := range []string{"repository_decisions", "repository_setup"} {
			delete(originalInputs, key)
			delete(currentInputs, key)
		}
		// A changed semantic assignment must capture its current source/query,
		// not the previous generation's original projection. Locked refresh
		// admission still validates controls and spends retained allowances.
		r.sourceReassessmentChanged = !value.Equal(originalInputs, currentInputs)
	}
	return r, nil
}
