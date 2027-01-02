// Package workflow owns deterministic task graphs; agents execute leaf work only.
package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/integrations"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func decodeOutcome(raw []byte, out *Outcome) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(out)
}

// Preserve the original error exactly once when an observer already wraps it.
// An independent observer failure joins the cause rather than replacing it.
func joinObservedFailure(cause, observation error) error {
	if errors.Is(observation, cause) {
		return observation
	}
	return errors.Join(cause, observation)
}

type Request struct {
	prosePatch                       *string // Transient native input. The managed assignment retains only pins and digest.
	mergeGate                        value.Map
	compareBeforeFix                 bool
	combinedMerge                    bool
	prDecisionReview                 bool
	flakeOptions                     value.Map
	incomingResults                  []Outcome
	assessedCheck                    func(context.Context) error
	incomingParent                   *config.Invocation
	assessedTask                     value.Map
	incomingStart                    []Outcome
	configurationOnly                bool      // private restriction for native configuration assessments
	ciFailureRound                   value.Map // Go-only consumed failure head/attempt fence
	ciDiagnosisContract              string
	ciDiagnosisCurrentBlockers       bool
	structuredCIRepairImplementation bool
	rawCIRepairImplementation        bool
	resumeCIRepair                   string // Exact implemented round allowed to finish from an unpublished workspace.
	ciCommitReviewGuidance           string // Pinned by the new repair reservation, never native input.

	selectedFinalizer bool // Go-owned selection; never supplied by a native result
	feedbackSemantic  bool // Go-owned leaf dispatch; retains the selected feedback skill boundary

	commitController          *Request  // Go-only originating development action, not a native input
	initialDecisionRead       bool      // Go-pinned decision delivery for managed Codex first drafts
	initialDevelopmentDraft   bool      // Go-verified admission for this first implementation assignment
	commitImplementation      value.Map // Go-only completed native implementation generation
	commitFirstDraft          value.Map // Go-verified requirements and design for the first revision
	cleanupOptions            value.Map // Only generated cleanup assignments and their verifiers.
	commitAssessment          bool      // Go-owned read-only commit-preparation child
	firstDraftCompletion      bool      // Go-pinned delivery for a managed Claude first-draft commit review
	ciCommitReview            bool      // Pinned CI repair commit-preparation contract
	sourceReassessment        bool      // preparation only; locked task admission still required
	sourceReassessmentChanged bool
	sourceEditState           string              // private shared lock namespace; never native assignment input
	workspace                 *gitstate.Workspace // private controller capability, never assignment input
	implementation            *implementationSession
	editBaseline              value.Map
	editAllowed               bool
	decisionAssessment        bool
	decodeNativeReport        func(string) (value.Map, error) // private schema boundary for a selected investigator phase
	nativeOutputSchema        value.Map                       // controller-owned structured report format
	decisionQuery             value.Map                       // exact controller-selected query, excluding mutable catalog generations
	decisionDelivery          *decisionAssignmentDelivery     // private overflow delivery using the complete selected context
	retainedCompletionCheck   bool                            // Go-owned follow-up to a captured primary assignment
	actionGate                *decisionActionBoundary
	actionSources             func(context.Context, any) (any, error) // transient controller-only original source projection
	sourceEffectObservation   func(context.Context) (value.Map, error)
	originalComparison        bool
	structuredAssessment      bool   // Go-pinned native development assessment format
	compactAssessment         bool   // Go-pinned compact instructions for new Claude assessments
	comparisonPart            string // Go-owned comparison option or evidence phase
	optionChecklist           string // Go-owned option-analysis checklist format
	compactComparisonCriteria bool   // Go-pinned overflow delivery for identical criterion text
	pageEarlierDesign         bool   // Go-owned delivery pin for the previous selected design
	focusedReportRead         bool   // Go-pinned Codex comparison predecessor reads
	focusedEvidenceReadGuide  bool   // Go-pinned guidance for Codex evidence verification
	focusedDecisionRead       int    // Go-pinned scope of the focused Codex comparison decision reader
	publishedDecisionRead     bool   // Go-pinned decision delivery for the published development reviewer
	splitComparisonSelection  bool   // Go-owned selection from a receipt-bound split comparison
	development               *developmentAuthority
	developmentClarifications []policies.Clarification
	DecisionPolicies          *policies.Profile         `json:"decision_policy_profile,omitempty"`
	ID                        string                    `json:"id"`
	Validation                *config.ValidationOptions `json:"validation,omitempty"`
	ValidationProfile         *config.ValidationProfile `json:"validation_profile,omitempty"`
	Invocation                config.Invocation         `json:"invocation"`
	Inputs                    value.Map                 `json:"inputs"`
	Role                      string                    `json:"role"`
	Contract                  string                    `json:"contract,omitempty"`
	BehaviorRole              string                    `json:"behavior_role,omitempty"`
	ReviewerPhase             string                    `json:"reviewer_phase,omitempty"`
	Binding                   *StageBinding             `json:"binding,omitempty"`
	Validate                  func(value.Map) error     `json:"-"`
	Checklist                 value.Map                 `json:"-"`
	controllerEvidence        map[string]string         // private digests of controller-generated stage fields
	reviewersInPlan           bool
	seenReviewers             map[string]bool
	failedReviewers           map[string]Outcome
	reviewerIDs               map[string]string
	omittedReviewers          map[string]bool
	requiredReviewMissing     bool
	reviewerPlanOwned         bool
	reviewerOwner             string
	reviewerSlots             []string
	unavailableReviewSlots    []Outcome
	sequentialReviewers       bool
	omittedReviewStages       map[string]bool
	sourceFiles               map[string]bool
	lifecycle                 *github.LifecyclePin
	policyClarifications      []policies.Clarification
	policyDelivery            string
	policyRoot                string
	policyOrigins             []string
	policyReviewerOrigins     map[string][]string
	forkReview                *forkReviewEvidence
	integrationBroker         *integrations.Broker
	integrationUses           []integrationUse
	integrationOwn            []integrationUse
}
type Outcome struct {
	proseEdit             value.Map // Only set after independent verification by the selected finalizer.
	reconciledDecisions   value.Map
	incomingProof         *incomingProof
	ID                    string           `json:"id"`
	Complete              bool             `json:"complete"`
	State                 string           `json:"state,omitempty"`
	Reused                bool             `json:"reused"`
	Report                value.Map        `json:"report,omitempty"`
	Evidence              string           `json:"evidence,omitempty"`
	Error                 string           `json:"error,omitempty"`
	Original              []byte           `json:"-"`
	NativeReceipt         value.Map        `json:"-"`
	Review                value.Map        `json:"review_evidence,omitempty"`
	NativeEvidence        value.Map        `json:"native_evidence,omitempty"`
	Accepted              bool             `json:"-"`
	Optional              bool             `json:"optional,omitempty"`
	Historical            bool             `json:"historical,omitempty"`
	Integrations          []integrationUse `json:"integration_evidence,omitempty"`
	LiveCheck             string           `json:"live_check,omitempty"`
	currentReview         bool
	configuredReview      bool
	currentImplementation bool
	awaitingPublication   bool
	reviewFeedback        bool
	reviewRevision        string
	validationFailure     bool
}
type Worker interface {
	Execute(context.Context, Request) (Outcome, error)
}
type Handler func(context.Context, Request) (Outcome, error)

type invocationAncestorsKey struct{}

type Engine struct {
	fixDecisions     func(context.Context, Request, *Outcome) (Outcome, error)
	mergeAfter       func(context.Context, Request) (Outcome, error)
	finishFix        func(context.Context, Request, Outcome) (Outcome, error)
	serviceDelivery  func(context.Context, Request, Outcome) (Outcome, error)
	Finalize         Handler
	FixPlan          func(context.Context, Request, func(context.Context, Request) (Outcome, error)) (Outcome, error)
	DevelopmentGate  func(context.Context, Request) error
	ReconcileEffects func(context.Context) error
	BeforeWorkspace  func(context.Context, Request) error
	ObserveFailure   func(context.Context, Request, error) error
	// Lifecycle is enabled by the plugin for a retained request. ExecutionIdentity
	// binds permissions/runtime controls; Freshness validates consumed leaf inputs.
	Lifecycle            *tasks.Workflow
	Workspace            *gitstate.Workspace
	PolicyDirectory      string
	ExecutionIdentity    string
	Freshness            func(context.Context, Request) (tasks.Capture, error)
	ValidationCapture    func(context.Context, Request) (tasks.Capture, error)
	Integrations         *integrations.Broker
	lifecycleRetryLimit  int
	Config               config.Loader
	Repository, Upstream string
	Worker               Worker
	Handlers             map[string]Handler
	Concurrency          int
	BeforeLeaf           func(context.Context, Request) (Request, error)
	AfterLeaf            func(context.Context, Request, Outcome) (Outcome, error)
	IncomingFollowups    func(context.Context, string, value.Map, value.Map) (value.Map, error)
	BeginIncomingReview  func(context.Context, Request) (*forkReviewEvidence, error)
	// Dependencies optionally selects the completed predecessors delivered to a
	// child. The default delivers every earlier group, preserving custom task
	// contracts. Selectors must be safe for parallel sibling calls and must not
	// mutate predecessor reports. Durable outcomes are never projected.
	Dependencies func(Request, []Outcome) ([]Outcome, error)
}

func (e *Engine) Execute(ctx context.Context, request Request) (Outcome, error) {
	// Saved skill instructions may guide interpretation but cannot originate
	// the user request that a configuration operation will cite.
	if (request.Invocation.Skill == "dk-workflows:dk-config" || request.Invocation.Skill == "dk-workflows:dk-preferences") &&
		(request.Inputs["action"] == "request" || request.Inputs["action"] == "admit") && !value.Text(request.Invocation.Instructions) {
		return Outcome{ID: request.ID}, errors.New("configuration operation requires the original ask")
	}
	configured, err := e.Config.Configured(request.Invocation, e.Repository, e.Upstream)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	request.Invocation = configured
	if request.policyRoot == "" {
		request.policyRoot = request.ID
		request.policyOrigins = []string{request.ID}
	}
	if configured.Schedule != "" || request.ReviewerPhase != "" {
		return Outcome{ID: request.ID}, errors.New("schedule and reviewer_phase are only supported inside a reviewer list")
	}
	ancestors, _ := ctx.Value(invocationAncestorsKey{}).([]string)
	unbound := request.Inputs
	if len(ancestors) == 0 {
		request, err = bindTaskBindings(request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		request, err = bindTaskDependencies(request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	if err := e.Preflight(request); err != nil {
		return Outcome{ID: request.ID}, err
	}
	_, mergeAfter := request.Inputs["merge_after"]
	if mergeAfter && (e.Lifecycle == nil || e.mergeAfter == nil || len(ancestors) > 0 || request.ID != request.policyRoot) {
		return Outcome{ID: request.ID}, errors.New("merge_after requires the original managed PR workflow")
	}
	if e.Lifecycle == nil || len(ancestors) > 0 {
		return e.execute(ctx, request, ancestors)
	}
	e.lifecycleRetryLimit = 1
	settings, err := e.Config.Effective(configured.Skill, e.Repository, e.Upstream, configured.Options)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if limits := value.Obj(settings.Options["limits"]); limits != nil {
		if n, exists := limits["retries_per_task"]; exists {
			e.lifecycleRetryLimit = value.Int(n)
		}
	}
	identity := value.MustDigest(value.Map{"request": request, "execution": e.ExecutionIdentity})
	// Before selectors were canonicalized, admission also hashed the relative
	// keys. Recognize that exact request on upgrade without restoring aliases.
	legacy := ""
	if unbound["task_bindings"] != nil || unbound["task_dependencies"] != nil {
		previous := request
		previous.Inputs = value.Merge(unbound, request.Inputs)
		legacy = value.MustDigest(value.Map{"request": previous, "execution": e.ExecutionIdentity})
	}
	if err := e.Lifecycle.AdmitBound(ctx, identity, legacy); err != nil {
		return Outcome{ID: request.ID}, err
	}
	out := Outcome{ID: request.ID}
	ctx, err = e.integrationRun(ctx)
	if err == nil {
		if mergeAfter {
			out, err = e.mergeAfter(ctx, request)
		} else {
			out, err = e.execute(ctx, request, ancestors)
		}
	}
	state := "succeeded"
	if err != nil || !outcomeSatisfied(out) {
		out.Complete = false
		state = "blocked"
	}
	if ctx.Err() != nil {
		state = "interrupted"
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// A durable user cancellation prevails over the execution's later return.
	raw, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		err = errors.Join(err, marshalErr)
		out.Complete, state = false, "blocked"
	}
	finishErr := e.Lifecycle.FinishRun(recordCtx, state, raw)
	if finishErr != nil && ctx.Err() != nil {
		return out, errors.Join(err, ctx.Err())
	}
	return out, errors.Join(err, finishErr)
}
func (e *Engine) execute(ctx context.Context, request Request, ancestors []string) (out Outcome, err error) {
	if _, bound := servicepolicy.Bound(ctx); bound {
		var permissions []string
		switch config.CanonicalSkill(request.Invocation.Skill) {
		case "dk-workflows:dk-config", "dk-workflows:dk-preferences", "dk-workflows:dk-repo-onboard":
			return Outcome{ID: request.ID, State: "blocked"}, fmt.Errorf("service jobs cannot configure operator or workflow authority")
		case "dk-workflows:dk-commit-split":
			permissions = []string{"prepare_commits"}
		}
		if err := servicepolicy.Check(ctx, e.Repository, permissions...); err != nil {
			return Outcome{ID: request.ID, State: "blocked"}, err
		}
	}
	if request.originalComparison {
		if managed, ok := e.Worker.(*ManagedWorker); ok && managed.Store != nil && managed.Store.Subject["pr"] != nil {
			original := managed.OriginalComparisons
			expected, storeErr := tasks.NewImplementationStore(e.Config.Locations, e.Repository, "", e.PolicyDirectory)
			if storeErr != nil || original == nil || original.Store == nil || original.Worker == nil || original.Spec == nil || original.Store.Root != expected.Root || !value.Equal(original.Store.Subject, expected.Subject) {
				return Outcome{ID: request.ID}, errors.Join(storeErr, errors.New("original managed comparison store binding unavailable"))
			}
			// Select before any checkpoint, capture, admission or native work. The
			// repository-subject worker terminates selection on the copied engine;
			// concurrent PR children never observe a Store/Spec mutation.
			selected := *e
			selected.Worker = original
			return selected.execute(ctx, request, ancestors)
		}
	}
	defer func() {
		if err == nil {
			if stopErr := checkDevelopmentStop(ctx, request); stopErr != nil {
				out.Complete, out.State = false, "blocked"
				err = stopErr
			}
		}
		if err != nil && e.ObserveFailure != nil {
			err = joinObservedFailure(err, e.ObserveFailure(ctx, request, err))
		}
	}()
	// Source scopes must precede controller reconciliation, so pending conflicts
	// cannot poison independently bound siblings before ordinary leaf preparation.
	if raw, exists := value.Obj(request.Inputs["task_bindings"])[request.ID]; exists {
		binding, err := parseStageBinding(raw)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		request.Binding = binding
	}
	if err := e.pinIntegrationSlot(ctx, request); err != nil {
		return blockedIntegration(request.ID, err), err
	}
	ctx, request, integrationErr := e.bindIntegrations(ctx, request)
	if integrationErr != nil {
		return blockedIntegration(request.ID, integrationErr), integrationErr
	}
	if err := e.preflightNativeReviewer(request); err != nil {
		return Outcome{ID: request.ID, State: "blocked"}, err
	}
	if e.BeforeWorkspace != nil {
		if err := e.BeforeWorkspace(ctx, request); err != nil {
			return Outcome{ID: request.ID, State: "blocked"}, err
		}
	}
	if e.ReconcileEffects != nil {
		if err := e.ReconcileEffects(ctx); err != nil {
			return Outcome{ID: request.ID, State: "blocked"}, err
		}
	}
	if e.Workspace != nil {
		if err := e.Workspace.CheckBetweenEffects(ctx, "admission"); err != nil {
			return Outcome{ID: request.ID, State: "blocked"}, err
		}
	}
	out, err = e.executeUnchecked(ctx, request, ancestors)
	out.awaitingPublication = errors.Is(err, ci.ErrImplementationRound)
	if resolved, roleErr := ResolveRole(request); roleErr == nil && resolved.Role == "implementation" && !e.isController(request) && !isComposite(request.Invocation.Skill) {
		out.currentImplementation = true
	}
	if e.Workspace != nil {
		if checkErr := e.Workspace.CheckBetweenEffects(ctx, "acceptance"); checkErr != nil {
			out.Complete = false
			out.State = "blocked"
			err = errors.Join(err, checkErr)
		}
	}
	if resolved, roleErr := ResolveRole(request); roleErr == nil && err == nil && outcomeSatisfied(out) &&
		selectedFixReviewer(resolved) && !e.isController(request) && !isComposite(request.Invocation.Skill) {
		out.currentReview = true
	}
	if err == nil && outcomeSatisfied(out) && out.Review != nil {
		if out.currentReview {
			out.Review = value.Merge(out.Review, value.Map{"coverage": "current-head"})
		} else if request.ReviewerPhase != "" {
			out.Review = value.Merge(out.Review, value.Map{"coverage": "historical"})
		}
	}
	return out, err
}
func (e *Engine) executeUnchecked(ctx context.Context, request Request, ancestors []string) (Outcome, error) {
	if raw, exists := value.Obj(request.Inputs["task_bindings"])[request.ID]; exists {
		binding, err := parseStageBinding(raw)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		request.Binding = binding
	}
	// Authority and current sources precede preparation; clarification evidence
	// is bound only after the selected live context has been prepared.
	if err := e.checkDecisionPolicyAdmission(ctx, request); err != nil {
		return Outcome{ID: request.ID, State: "blocked"}, err
	}
	skill := config.CanonicalSkill(request.Invocation.Skill)
	// Composite progress is derived from its child checkpoints, never copied as
	// another aggregate result. Controllers retain their own mutation journals.
	composite := isComposite(skill)
	if e.Lifecycle == nil || composite {
		out, err := e.executeTask(ctx, request, ancestors)
		if err == nil && out.Complete {
			if err = checkIntegrationProofs(ctx, request.integrationBroker, request.integrationUses); err != nil {
				return blockedIntegration(request.ID, err), err
			}
			out.Integrations = mergeIntegrationUses(out.Integrations, request.integrationUses)
		}
		return out, err
	}
	if err := ctx.Err(); err != nil {
		return Outcome{ID: request.ID}, err
	}
	governing := request
	if request.ReviewerPhase != "" {
		inputs := value.Merge(request.Inputs, value.Map{})
		for _, key := range []string{"previous", "tasks", "run_start", "review_context", "head", "base", "target"} {
			delete(inputs, key)
		}
		governing.Inputs = inputs
	}
	identity := value.MustDigest(value.Map{"request": stageIdentity(governing), "execution": e.ExecutionIdentity})
	managed, isManaged := e.Worker.(*ManagedWorker)
	controller := e.isController(request)
	if controller {
		if err := e.checkDecisionPolicies(ctx, request); err != nil {
			return Outcome{ID: request.ID, State: "blocked"}, err
		}
	}
	liveKind := ""
	if controller {
		switch skill {
		case "dk-workflows:dk-config":
			// Only the request controller can reconcile a retained settings permit.
			// Its native children still require their original recovery evidence.
			if request.Inputs["action"] == "request" {
				liveKind = "configuration"
			}
		case "dk-workflows:dk-ci":
			liveKind = "ci"
		case postReviewSkill, publishSkill:
			if request.incomingParent != nil {
				liveKind = "readiness"
			}
		case incomingProvider, issueProvider, legacyProvider, manualProvider:
			liveKind = "alternatives"
		case "dk-workflows:dk-pr-feedback-read":
			liveKind = "feedback"
		case "dk-workflows:dk-pr-feedback-address":
			// The action journal owns send-once admission and recovery. Reentry
			// must observe that journal, never return cached current readiness.
			liveKind = "suggestion"
		case approverSkill:
			liveKind = "approvers"
		case "dk-workflows:dk-ci-approve":
			liveKind = "fork-ci"
		}
	}
	if request.selectedFinalizer || controller && (skill == publishSkill || skill == postReviewSkill || skill == "dk-workflows:dk-pr-decisions") {
		liveKind = "finalizer"
	}
	liveCheck := liveKind != ""
	isManaged = isManaged && !controller
	sdk, isSDK := e.Worker.(*SDKWorker)
	isSDK = isSDK && !controller
	retryLimit := e.lifecycleRetryLimit
	if isManaged || controller {
		retryLimit = -1
	}
	var prior value.Map
	var err error
	if liveCheck {
		prior, err = e.Lifecycle.CheckObservation(ctx, request.ID, identity)
	} else {
		inspection := ctx
		if ctx.Value(fixRefreshKey{}) == true && skill == config.ValidationSkill && controller {
			authorization := tasks.Continued(ctx)
			authorization.Retry = true
			inspection = tasks.WithContinuation(ctx, authorization)
		}
		prior, err = e.Lifecycle.Check(inspection, request.ID, identity, controller || !isManaged, retryLimit)
	}
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	var expectedChecks map[string]bool
	if liveKind == "ci" && prior != nil {
		expectedChecks, err = e.priorCIChecks(prior)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	if isSDK && prior["state"] == "succeeded" {
		raw, err := e.Lifecycle.Outcome(prior)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		var original Outcome
		if err = decodeOutcome(raw, &original); err != nil {
			return Outcome{ID: request.ID}, err
		}
		if prior["consumed"] == nil || value.Obj(prior["consumed"])["native_receipt_required"] != true {
			return Outcome{ID: request.ID}, errors.New("missing native evidence admission")
		}
		if err = sdk.validateEvidence(ctx, request.ID, original.NativeEvidence); err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	var reconciliation value.Map
	if isManaged && prior != nil {
		reconciliation, err = managed.checkCheckpoint(ctx, prior)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		if reconciliation["kind"] == "unstarted" {
			auth := value.Obj(reconciliation["authorization"])
			retry, _ := auth["retry"].(bool)
			ctx = tasks.WithContinuation(ctx, tasks.Continuation{Retry: retry, Recover: value.String(auth["recover"]), RefreshCycle: value.String(auth["refresh_cycle"])})
		}
	}
	prepared := request
	if !controller {
		prepared, err = e.prepareLeaf(ctx, request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	captured := tasks.Capture{Cacheable: controller}
	validationController := skill == config.ValidationSkill && controller
	if validationController {
		if e.ValidationCapture == nil {
			return Outcome{ID: request.ID}, errors.New("validation capture unavailable")
		}
		captured, err = e.ValidationCapture(ctx, request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	onceIdentity := ""
	if !controller {
		if isManaged {
			captured, onceIdentity, err = managed.capture(ctx, prepared)
		} else if e.Freshness != nil {
			captured, err = e.Freshness(ctx, prepared)
		}
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	var correction string
	var refreshCorrection bool
	if validationController && !captured.Cacheable && ctx.Value(fixRefreshKey{}) == true {
		correction, refreshCorrection = correctedValidationCheckpoint(ctx, request.ID, prior, captured.Fingerprint)
	}
	fixRefresh := ctx.Value(fixRefreshKey{}) == true && prior != nil && (validationController || !controller && onceIdentity == "") && value.Obj(prior["consumed"])["fingerprint"] != captured.Fingerprint
	if fixRefresh {
		authorization := tasks.Continued(ctx)
		authorization.Retry = true
		ctx = tasks.WithContinuation(ctx, authorization)
	}
	if prior["state"] == "succeeded" {
		// Changed candidate inputs trigger a new deterministic validation
		// execution. Its old result remains ineligible for reuse.
		if !captured.Cacheable && onceIdentity == "" && !(validationController && (fixRefresh || correction != "")) {
			return Outcome{ID: request.ID}, errors.New("completed task is not eligible for reuse with uncaptured inputs or implicit execution controls")
		}
		if isManaged && (!tasks.Continued(ctx).Retry || onceIdentity != "" || value.Obj(prior["consumed"])["fingerprint"] == captured.Fingerprint) {
			if err = managed.validateCheckpoint(prior, &captured, onceIdentity); err != nil {
				return needsRefresh(request.ID, err)
			}
		}
	}
	consumed := value.Map{"fingerprint": captured.Fingerprint}
	if correction != "" {
		consumed["readiness_correction"] = correction
	}
	if len(prepared.integrationUses) > 0 {
		consumed["integration_evidence"] = value.MustDigest(prepared.integrationUses)
	}
	if isSDK {
		consumed["refresh_identity"] = value.Obj(captured.Components)["refresh_identity"]
	}
	if prepared.Checklist != nil {
		consumed["completion_contract"] = value.MustDigest(prepared.Checklist)
	}
	if captured.Checklist != nil {
		consumed["completion_contract"] = value.MustDigest(captured.Checklist)
	}
	if (!controller || validationController) && captured.Fingerprint != "" {
		consumed["freshness_required"] = true
	}
	if liveCheck {
		consumed["live_check"] = liveKind
	}
	if isSDK {
		consumed["native_receipt_required"] = true
	}
	if onceIdentity != "" {
		consumed["fingerprint"], consumed["once_identity"] = onceIdentity, onceIdentity
	}
	if isManaged {
		consumed["managed_key"] = captured.Key
	}
	refreshAdmitted := false
	if skill == "dk-workflows:dk-ci" && liveCheck && ctx.Value(fixRefreshKey{}) == true && request.development != nil &&
		managesReadiness(request.development.Original) && changedIntegrationEvidenceOnly(prior, consumed) {
		// The same CI controller re-observes the selected checks. Preserve the
		// original checkpoint for history and authorize only this transaction.
		authorization := tasks.Continued(ctx)
		authorization.Retry = true
		if err = e.Lifecycle.BeginRefresh(tasks.WithContinuation(ctx, authorization), request.ID, identity, prior, consumed, nil, "", -1); err != nil {
			return Outcome{ID: request.ID}, err
		}
		refreshAdmitted = true
	}
	if prior != nil && validationController && !value.Equal(prior["consumed"], consumed) && (refreshCorrection || tasks.Continued(ctx).Retry) {
		authorization := tasks.Continued(ctx)
		authorization.Retry = true
		if err = e.Lifecycle.BeginRefresh(tasks.WithContinuation(ctx, authorization), request.ID, identity, prior, consumed, nil, "", -1); err != nil {
			return Outcome{ID: request.ID}, err
		}
		refreshAdmitted = true
	}
	if prior != nil && !controller && onceIdentity == "" && !value.Equal(prior["consumed"], consumed) && tasks.Continued(ctx).Retry {
		if !captured.Cacheable {
			return needsRefresh(request.ID, errors.New("uncaptured inputs or execution controls cannot be reassessed"))
		}
		var before value.Map
		cycle := ""
		if isManaged {
			cycle = tasks.Continued(ctx).RefreshCycle
			if cycle == "" {
				cycle, err = e.Lifecycle.RefreshCycle(ctx, "")
				if err != nil {
					return Outcome{ID: request.ID}, err
				}
			}
			err = managed.Store.ValidateRefresh(captured, cycle)
			if errors.Is(err, tasks.ErrRefreshCycle) {
				cycle, err = e.Lifecycle.RefreshCycle(ctx, cycle)
				if err == nil {
					err = managed.Store.ValidateRefresh(captured, cycle)
				}
			}
			if err != nil {
				return needsRefresh(request.ID, err)
			}
			before, err = managed.Store.AdmissionReference(captured.Key)
			if err != nil {
				return Outcome{ID: request.ID}, err
			}
		} else if isSDK {
			if prior["state"] != "succeeded" || value.Obj(prior["consumed"])["refresh_identity"] == nil || value.Obj(prior["consumed"])["refresh_identity"] != consumed["refresh_identity"] {
				return needsRefresh(request.ID, errors.New("refresh requires terminal native evidence and unchanged governing execution controls"))
			}
		} else {
			return needsRefresh(request.ID, errors.New("worker has no supported semantic refresh contract"))
		}
		if err = e.Lifecycle.BeginRefresh(ctx, request.ID, identity, prior, consumed, before, cycle, retryLimit); err != nil {
			return Outcome{ID: request.ID}, err
		}
		authorization := tasks.Continued(ctx)
		authorization.RefreshCycle = cycle
		ctx = tasks.WithContinuation(ctx, authorization)
		reconciliation = nil
		refreshAdmitted = true
	}
	if !refreshAdmitted && prior["state"] == "succeeded" && !liveCheck && !value.Equal(prior["consumed"], consumed) {
		return needsRefresh(request.ID, errors.New("stage inputs changed; original result and allowances retained"))
	}
	var out Outcome
	var workErr error
	var terminalReference value.Map
	if reconciliation["kind"] == "terminal" {
		saved := value.Obj(reconciliation["saved"])
		if !value.Equal(prior["consumed"], consumed) || onceIdentity == "" && saved["fingerprint"] != captured.Fingerprint {
			return Outcome{ID: request.ID}, errors.New("terminal native inputs changed; original evidence retained")
		}
		if saved["status"] == "complete" && !captured.Cacheable && onceIdentity == "" {
			return Outcome{ID: request.ID}, errors.New("terminal task is not eligible for current-input reuse")
		}
		checks, checkErr := managed.Store.Completion(captured.Key)
		if checkErr != nil {
			return Outcome{ID: request.ID}, checkErr
		}
		if checks != nil && checks["outcome"] != "complete" {
			out, workErr = managed.checkCompletion(ctx, prepared, captured)
		} else {
			out, workErr = restoredTerminal(saved, request.ID)
			if workErr == nil {
				out.Report, workErr = managed.Store.Report(captured.Key, value.Obj(reconciliation["reference"]))
			}
		}
		if workErr == nil && out.Complete && request.Validate != nil {
			workErr = request.Validate(out.Report)
		}
		if workErr == nil && out.Complete {
			workErr = e.checkDecisionPolicies(ctx, prepared)
		}
		if workErr == nil && out.Complete && e.AfterLeaf != nil {
			out, workErr = e.AfterLeaf(ctx, prepared, out)
		}
		if workErr == nil && !out.Complete {
			workErr = fmt.Errorf("retained native attempt is %s; explicit retry required", saved["status"])
		}
		terminalReference = value.Obj(reconciliation["reference"])
	} else {
		if refreshAdmitted {
			// Admission/history already committed above; native reservation follows.
		} else if reconciliation["kind"] == "unstarted" {
			err = e.Lifecycle.ContinueBeforeAdmission(ctx, request.ID, consumed)
		} else {
			var before value.Map
			if isManaged {
				before, err = managed.Store.AdmissionReference(captured.Key)
				if err != nil {
					return Outcome{ID: request.ID}, err
				}
			}
			var saved json.RawMessage
			if liveCheck {
				saved, err = e.Lifecycle.BeginObservation(ctx, request.ID, identity, consumed)
			} else {
				saved, err = e.Lifecycle.Begin(ctx, request.ID, identity, controller || !isManaged, retryLimit, consumed, before)
			}
			if err == nil && saved != nil {
				if err = decodeOutcome(saved, &out); err != nil {
					return Outcome{ID: request.ID}, err
				}
				if out.ID != request.ID || !outcomeSatisfied(out) {
					return Outcome{ID: request.ID}, errors.New("invalid completed workflow outcome")
				}
				if correction != "" {
					// Reconcile only an executed receipt from this exact corrective
					// draft. No cacheability assertion is manufactured.
					worker, _ := e.Worker.(*ManagedWorker)
					ref := value.Obj(value.Obj(out.Report["validation"])["execution_receipt"])
					if worker == nil || worker.Store == nil || ref == nil {
						return needsRefresh(request.ID, errors.New("corrective validation process receipt unavailable"))
					}
					if err = worker.Store.ValidateProjectExecutionReference(ctx, request.ID, ref); err != nil {
						return needsRefresh(request.ID, err)
					}
				}
				if !controller || validationController {
					var fresh tasks.Capture
					if validationController {
						fresh, err = e.ValidationCapture(ctx, prepared)
					} else if isManaged {
						fresh, _, err = managed.capture(ctx, prepared)
					} else if e.Freshness != nil {
						fresh, err = e.Freshness(ctx, prepared)
					}
					if err != nil || fresh.Fingerprint != captured.Fingerprint || fresh.Cacheable != captured.Cacheable {
						return needsRefresh(request.ID, errors.Join(err, errors.New("consumed evidence changed during reuse")))
					}
				}
				if err := e.checkDecisionPolicies(ctx, prepared); err != nil {
					return needsRefresh(request.ID, err)
				}
				if err := checkIntegrationProofs(ctx, e.Integrations, mergeIntegrationUses(prepared.integrationUses, out.Integrations)); err != nil {
					return needsRefresh(request.ID, err)
				}
				out.Reused, out.Historical = true, true
				return out, nil
			}
		}
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		if isManaged {
			ctx = context.WithValue(ctx, nativeAdmissionKey{}, func(ctx context.Context, c tasks.Capture, claim string) error {
				if c.Key != captured.Key {
					return nil
				}
				if c.Fingerprint != captured.Fingerprint || c.Cacheable != captured.Cacheable {
					return errors.New("stage needs-refresh before native admission; original claim retained")
				}
				return e.Lifecycle.NativeAdmission(ctx, request.ID, c.Key, claim)
			})
		}
		if controller {
			out, workErr = e.executeTask(ctx, prepared, ancestors)
		} else {
			out, workErr = e.runLeaf(ctx, prepared)
		}
	}

	// Check outside lifecycle transactions, before accepting/recording output.
	// A semantic backend can return a result even after sibling cancellation.
	if stopErr := checkDevelopmentStop(ctx, prepared); stopErr != nil {
		out.Complete = false
		workErr = joinObservedFailure(workErr, stopErr)
	}
	if validationController {
		fresh, freshErr := e.ValidationCapture(ctx, prepared)
		if freshErr != nil || fresh.Fingerprint != captured.Fingerprint {
			out.Complete = false
			workErr = errors.Join(workErr, freshErr, errors.New("validation inputs changed during execution; original outcome retained, needs-refresh"))
		}
	}
	out.ID = request.ID
	if liveKind == "ci" && out.Complete && workErr == nil {
		workErr = requireCurrentCIChecks(out, expectedChecks)
	}
	if !controller && !isManaged && e.Freshness != nil {
		current, err := e.Freshness(ctx, prepared)
		if err != nil || current.Fingerprint != captured.Fingerprint || current.Cacheable != captured.Cacheable {
			workErr = errors.Join(workErr, err, errors.New("native task inputs changed during execution; original evidence retained"))
		}
	}
	if isSDK && out.Complete && workErr == nil {
		out.NativeEvidence, err = sdk.retainedEvidence(ctx, prepared, out)
		workErr = errors.Join(workErr, err)
	}
	if out.Complete && workErr == nil {
		workErr = e.checkDecisionPolicies(ctx, prepared)
	}
	if out.Complete && workErr == nil {
		workErr = checkIntegrationProofs(ctx, prepared.integrationBroker, prepared.integrationUses)
		if workErr == nil {
			out.Integrations = mergeIntegrationUses(out.Integrations, prepared.integrationUses)
		}
	}
	if workErr != nil {
		out.Complete = false
		out.Error = workErr.Error()
	}
	// Semantic/controller completion is historical even on first delivery. The CI
	// gate has just observed current evidence and is never delivered from cache.
	out.Historical = !liveCheck
	out.LiveCheck = ""
	if liveCheck {
		out.LiveCheck = liveKind
	}
	out.State = "blocked"
	if out.Complete && workErr == nil {
		out.State = "succeeded"
	} else if ctx.Err() != nil {
		out.State = "interrupted"
	}
	native := terminalReference
	if native == nil && isManaged {
		var referenceErr error
		native, referenceErr = managed.resultReference(captured)
		if referenceErr != nil {
			// Preserve the claim for reconciliation against the native store.
			workErr = errors.Join(workErr, referenceErr)
			out.Complete, out.State, out.Error = false, "interrupted", workErr.Error()
		}
	}
	raw, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		workErr = errors.Join(workErr, marshalErr)
		if out.State != "interrupted" {
			out.State = "blocked"
		}
		out = Outcome{ID: request.ID, State: out.State, Error: workErr.Error()}
		raw, _ = json.Marshal(out)
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	nativeRefs := []value.Map{native}
	if terminalReference != nil {
		nativeRefs = append(nativeRefs, value.Map{"claim": reconciliation["claim"]})
	}
	err = e.Lifecycle.Finish(recordCtx, request.ID, raw, out.Complete && workErr == nil, out.State == "interrupted", nativeRefs...)
	if err != nil {
		out.Complete = false
		out.State = "blocked"
		out.Error = errors.Join(workErr, err).Error()
	}
	return out, errors.Join(workErr, err)
}
func (e *Engine) executeTask(ctx context.Context, request Request, ancestors []string) (Outcome, error) {
	if err := ctx.Err(); err != nil {
		return Outcome{ID: request.ID}, err
	}
	skill := config.CanonicalSkill(request.Invocation.Skill)
	for _, a := range ancestors {
		if a == skill && skill != "" {
			return Outcome{ID: request.ID}, errors.New("recursive workflow invocation")
		}
	}
	request.Invocation.Skill = config.CanonicalSkill(skill)
	if (skill == "dk-workflows:dk-pr-fix" || skill == "dk-workflows:dk-pr-review") && ctx.Value(suggestionPolicyKey{}) == nil {
		ctx = context.WithValue(ctx, suggestionPolicyKey{}, suggestionPolicy{Owner: skill, Options: request.Invocation.Options})
	}
	// Give each invocation its own ancestry before extending the active chain.
	// Handlers can re-enter Execute, and parallel plans must not share storage.
	chain := append(append([]string{}, ancestors...), skill)
	if request.selectedFinalizer && e.Finalize != nil {
		return e.Finalize(context.WithValue(ctx, invocationAncestorsKey{}, chain), request)
	}
	if handler := e.Handlers[skill]; handler != nil && e.isController(request) {
		if err := e.checkDecisionPolicies(ctx, request); err != nil {
			return Outcome{ID: request.ID, State: "blocked"}, err
		}
		return handler(context.WithValue(ctx, invocationAncestorsKey{}, chain), request)
	}
	if controlled[skill] {
		return Outcome{ID: request.ID}, fmt.Errorf("deterministic handler required for %s", skill)
	}
	switch skill {
	case "dk-workflows:dk-pr-fix", "dk-workflows:dk-pr-review":
		return e.plan(ctx, request, chain)
	case "dk-workflows:dk-pr-reviewers-run":
		return e.reviewers(ctx, request, chain)
	case "dk-workflows:dk-pr-iter":
		return Outcome{ID: request.ID}, errors.New("routing requires deterministic GitHub ownership handler")
	case "dk-workflows:dk-pr-publish", "dk-workflows:dk-pr-review-post", "dk-workflows:dk-ci-approve", "dk-workflows:dk-ci", "dk-workflows:dk-config", "dk-workflows:dk-preferences":
		return Outcome{ID: request.ID}, fmt.Errorf("deterministic handler required for %s", skill)
	default:
		return e.leaf(ctx, request)
	}
}

func (e *Engine) leaf(ctx context.Context, request Request) (Outcome, error) {
	if e.Worker == nil {
		return Outcome{ID: request.ID}, errors.New("native worker is unavailable")
	}
	prepared, err := e.prepareLeaf(ctx, request)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	return e.runLeaf(ctx, prepared)
}

func (e *Engine) prepareLeaf(ctx context.Context, request Request) (Request, error) {
	request.workspace = e.Workspace
	if len(request.integrationUses) > 0 {
		request = request.withControllerEvidence(integrationEvidenceKey, request.integrationUses)
	}
	request, err := bindStageInputs(request)
	if err != nil {
		return request, err
	}
	request, err = ResolveRole(request)
	if err != nil {
		return request, err
	}
	request = bindDecisionHandoff(ctx, request)
	if managed, ok := e.Worker.(*ManagedWorker); ok {
		request, err = managed.prepareSourceReassessment(ctx, request)
		if err != nil {
			return request, err
		}
	}
	if (request.Role == "implementation" || request.Role == "coding") && e.Lifecycle != nil {
		development := false
		if err = e.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
			_, present := m["go_issue_alternatives"]
			development = value.Obj(m["go_plugin_admission"])["skill"] == config.DevelopSkill || present
			return nil
		}); err != nil {
			return request, err
		}
		if development {
			if e.DevelopmentGate == nil {
				return request, errors.New("implementation requires the current Go issue-alternatives gate")
			}
			if err = e.DevelopmentGate(ctx, request); err != nil {
				return request, err
			}
		}
	}
	if _, ok := e.Worker.(*SDKWorker); ok {
		request.Checklist = tasks.CompletionChecklist()
	}
	if e.BeforeLeaf != nil {
		request, err = e.BeforeLeaf(ctx, request)
		if err != nil {
			return request, err
		}
	}
	if err = e.checkPolicies(ctx, request, true, &request.policyClarifications); err != nil {
		return request, err
	}
	if err = e.checkDevelopmentPolicies(ctx, request, true, &request.developmentClarifications); err != nil {
		return request, err
	}
	if request.DecisionPolicies != nil || request.development != nil {
		request.policyDelivery = policyDeliveryDigest(request)
	}
	return request, nil
}
func (e *Engine) runLeaf(ctx context.Context, request Request) (Outcome, error) {
	out, err := e.Worker.Execute(ctx, request)
	if err == nil && e.AfterLeaf != nil {
		out, err = e.AfterLeaf(ctx, request, out)
	}
	if err == nil {
		err = e.checkDecisionPolicies(ctx, request)
	}
	return out, err
}

// planGroups is the single source of task slots/group boundaries for both
// preflight and execution, including alternatives and simplification overlays.
func (e *Engine) planGroups(request Request) ([][]config.Invocation, [][]config.Invocation, error) {
	tasks, settings, err := e.Config.Plan(request.Invocation.Skill, "tasks", e.Repository, e.Upstream, request.Invocation.Options)
	if err != nil {
		return nil, nil, err
	}
	// Alternatives and simplification are explicit Go-controlled stages, never a
	// second agent deciding whether to invoke the selected workflow plan.
	var prefix [][]config.Invocation
	if alternatives := value.Obj(settings.Options["alternatives"]); value.Bool(alternatives["enabled"]) {
		skill := value.String(alternatives["review_skill"])
		if skill == "" {
			return nil, nil, errors.New("enabled alternatives need a configured skill")
		}
		// Only the already consumed whole-issue comparison is reusable. PR
		// architecture and custom comparisons remain independent obligations.
		if request.development == nil || config.CanonicalSkill(skill) != "dk-workflows:dk-issue-alternatives" {
			prefix = append(prefix, []config.Invocation{{Skill: skill, Role: "reviewer", Options: value.Map{}, Required: true}})
		}
	}
	for _, group := range tasks {
		for n, call := range group {
			if verificationSlot(request, call) {
				if len(group) != 1 || !call.Required {
					return nil, nil, errors.New("independent verification must be a required sequential stage")
				}
				reviewer, err := reviewerInvocation(call)
				if err != nil {
					return nil, nil, err
				}
				group[n] = reviewer
			}
		}
	}
	if simplification := value.Obj(settings.Options["simplification"]); value.Bool(simplification["enabled"]) {
		i, err := e.Config.SimplificationReviewer(simplification, e.Repository, e.Upstream)
		if err != nil {
			return nil, nil, err
		}
		i, err = reviewerInvocation(i)
		if err != nil {
			return nil, nil, err
		}
		inserted := false
		for n, g := range tasks {
			for _, call := range g {
				if call.Skill == "dk-workflows:dk-pr-reviewers-run" {
					tasks[n] = append(tasks[n], i)
					inserted = true
					break
				}
			}
			if inserted {
				break
			}
		}
		if !inserted {
			return nil, nil, errors.New("simplification is enabled but selected plan has no reviewer stage")
		}
	}
	return prefix, tasks, nil
}

func (e *Engine) plan(ctx context.Context, request Request, ancestors []string) (Outcome, error) {
	out, err := e.runPlan(ctx, request, ancestors)
	if err == nil && request.Invocation.Skill == fixOwner && outcomeSatisfied(out) && e.finishFix != nil {
		out, err = e.finishFix(ctx, request, out)
		if err != nil {
			out.Complete = false
			out.State = "blocked"
			out.Report = value.Merge(out.Report, value.Map{"complete": false})
		}
	}
	if err == nil && e.serviceDelivery != nil {
		out, err = e.serviceDelivery(ctx, request, out)
		if err != nil {
			out.Complete = false
			out.State = "blocked"
			out.Report = value.Merge(out.Report, value.Map{"complete": false})
		}
	}
	return out, err
}
func (e *Engine) runPlan(ctx context.Context, request Request, ancestors []string) (Outcome, error) {
	_, managed := e.Worker.(*ManagedWorker)
	if managed && e.FixPlan != nil && request.development != nil && request.Invocation.Skill == "dk-workflows:dk-pr-fix" {
		return e.FixPlan(ctx, request, func(round context.Context, current Request) (Outcome, error) {
			return e.planRound(round, current, ancestors)
		})
	}
	return e.planRound(ctx, request, ancestors)
}

func (e *Engine) planRound(ctx context.Context, request Request, ancestors []string) (Outcome, error) {
	if request.Invocation.Skill == fixOwner {
		ctx = context.WithValue(ctx, decisionHandoffKey{}, decisionHandoff{assignment: request.Invocation.Instructions})
	}
	finals, _, err := e.Config.Plan(request.Invocation.Skill, "finalizers", e.Repository, e.Upstream, request.Invocation.Options)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	var approval *forkReviewEvidence
	if request.Invocation.Skill == "dk-workflows:dk-pr-review" && e.BeginIncomingReview != nil {
		for _, group := range finals {
			for _, call := range group {
				if call.Skill == "dk-workflows:dk-ci-approve" && request.Inputs["analysis_only"] != true {
					approval, err = e.BeginIncomingReview(ctx, request)
					if err != nil {
						return Outcome{ID: request.ID}, err
					}
				}
			}
		}
	}
	prefix, tasks, err := e.planGroups(request)
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if err := validateTaskDependencies(request, append(prefix, tasks...)); err != nil {
		return Outcome{ID: request.ID}, err
	}
	stages, err := e.reviewerStages(request, append(prefix, tasks...))
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	finalRequest := request
	finalRequest.ID += "/finalizers"
	for _, selected := range []struct {
		parent Request
		groups [][]config.Invocation
	}{{request, append(prefix, tasks...)}, {finalRequest, finals}} {
		if _, err := e.pinIntegrationGroup(ctx, selected.parent, selected.groups); err != nil {
			return Outcome{ID: request.ID}, err
		}
	}
	ordinaryMissing, omittedStages, err := e.pinPlanOrdinaryReviewers(ctx, request, append(prefix, tasks...))
	if err != nil {
		return Outcome{ID: request.ID}, err
	}
	if request.Invocation.Skill == fixOwner && e.fixDecisions != nil && needsFixConstraints(request, prefix, tasks) {
		entry, err := e.fixDecisions(ctx, request, nil)
		if err != nil {
			return entry, err
		}
		ctx = advanceDecisions(ctx, []Outcome{entry})
		request.compareBeforeFix = len(prefix) > 0
	}
	started, err := e.runReviewerStages(ctx, request, stages, "start", nil, ancestors)
	started.missing = append(started.missing, ordinaryMissing...)
	if err != nil {
		return aggregate(request.ID, append(started.outcomes, started.missing...)), errors.Join(err, missingReviewerError(started.missing))
	}
	taskRequest := request
	taskRequest.incomingStart = started.outcomes
	taskRequest.reviewersInPlan, taskRequest.reviewerPlanOwned = true, true
	taskRequest.omittedReviewStages = omittedStages
	taskRequest.requiredReviewMissing = len(started.missing) != 0
	if len(started.outcomes) != 0 {
		taskRequest = taskRequest.withControllerEvidence("run_start", dependencyOutcomes(started.outcomes))
	}
	body, err := e.groups(integrateOutcomes(ctx, started.outcomes), taskRequest, append(prefix, tasks...), ancestors)
	outcomes := append(started.outcomes, body...)
	if err != nil {
		return aggregate(request.ID, append(outcomes, started.missing...)), errors.Join(err, missingReviewerError(started.missing))
	}
	ctx = advanceDecisions(ctx, body)
	ended, err := e.runReviewerStages(ctx, request, stages, "end", outcomes, ancestors)
	outcomes = append(outcomes, ended.outcomes...)
	missing := append(started.missing, ended.missing...)
	outcomes = append(outcomes, missing...)
	if err = errors.Join(err, missingReviewerError(missing)); err != nil {
		return aggregate(request.ID, outcomes), err
	}
	if request.development != nil && request.Invocation.Skill == "dk-workflows:dk-pr-fix" {
		outcomes = projectFixDispositions(ctx, outcomes)
		if fixConcerns(aggregate(request.ID, outcomes)) || len(value.List(aggregate(request.ID, outcomes).Report["findings"])) != 0 {
			out := aggregate(request.ID, outcomes)
			out.Complete, out.Report["complete"] = false, false
			return out, errors.New("selected findings or unresolved concerns require verification before finalizers")
		}
	} else if len(value.List(aggregate(request.ID, ended.outcomes).Report["findings"])) != 0 {
		out := aggregate(request.ID, outcomes)
		out.Complete, out.Report["complete"] = false, false
		return out, errors.New("end reviewers reported findings; verification and fixes are required before finalizers")
	}
	if approval != nil {
		if err := cleanIncomingReview(outcomes); err != nil {
			out := aggregate(request.ID, outcomes)
			out.Complete, out.Report["complete"] = false, false
			return out, err
		}
		approval.evidence = value.MustDigest(dependencyOutcomes(outcomes))
		finalRequest.forkReview = approval
	}
	_, managedFinalizers := e.Worker.(*ManagedWorker)
	finalRequest.compareBeforeFix = false
	finalRequest.selectedFinalizer = e.Finalize != nil && managedFinalizers && e.Workspace != nil && request.development != nil
	finalRequest.policyOrigins = nil
	for _, origin := range request.policyOrigins {
		finalRequest.policyOrigins = appendPolicyOrigins(finalRequest.policyOrigins, origin+"/finalizers")
	}
	finalRequest = finalRequest.withControllerEvidence("tasks", phaseDependencyReport(value.Map{"tasks": outcomes})["tasks"])
	ending, err := e.groups(integrateOutcomes(ctx, outcomes), finalRequest, finals, ancestors)
	return aggregate(request.ID, append(outcomes, ending...)), err
}
func (e *Engine) groups(ctx context.Context, parent Request, groups [][]config.Invocation, ancestors []string) ([]Outcome, error) {
	return e.groupsForRole(ctx, parent, groups, ancestors, "")
}

func (e *Engine) groupsForRole(ctx context.Context, parent Request, groups [][]config.Invocation, ancestors []string, role string) ([]Outcome, error) {
	all := []Outcome{}
	scoped := e.Dependencies != nil || hasTaskDependencySelection(parent) || parent.requiredReviewMissing
	var groupErrors []error
	if err := validateTaskDependencies(parent, groups); err != nil {
		return all, err
	}
	changed, err := e.pinIntegrationGroup(ctx, parent, groups)
	if err != nil {
		return all, err
	}
	index := 0
	for _, group := range groups {
		if err := ctx.Err(); err != nil {
			return all, err
		}
		var rejected map[string]string
		prior := make([]Outcome, len(all))
		copy(prior, all)
		outcomes := make([]Outcome, len(group))
		failures := make([]error, len(group))
		var wg sync.WaitGroup
		limit := e.Concurrency
		if limit < 1 {
			limit = 4
		}
		slots := make(chan struct{}, limit)
		for n, call := range group {
			n, call := n, call
			id := e.integrationChildID(parent, call, index+n)
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				case <-ctx.Done():
					failures[n] = ctx.Err()
					return
				}
				child := Request{ID: id, Invocation: call, Inputs: parent.Inputs, Role: role, Binding: parent.Binding, Validation: parent.Validation, ValidationProfile: parent.ValidationProfile, DecisionPolicies: parent.DecisionPolicies, development: parent.development, controllerEvidence: parent.controllerEvidence}
				child.incomingParent = incomingChild(parent.Invocation, call)
				if child.incomingParent != nil && call.Skill == postReviewSkill {
					child.incomingResults = append(append([]Outcome{}, parent.incomingStart...), prior...)
				}
				child.selectedFinalizer = parent.selectedFinalizer && (selectedFinalizerSkill(call.Skill) || e.Handlers[call.Skill] != nil)
				child.forkReview = parent.forkReview
				child.policyRoot = parent.policyRoot
				child.policyOrigins = policyChildOrigins(parent, index+n)
				if role == "reviewer" {
					if origins := parent.policyReviewerOrigins[reviewerAssignmentKey(call, parent.Binding)]; len(origins) > 0 {
						child.policyOrigins = append([]string{}, origins...)
					}
				}
				child.ReviewerPhase = parent.ReviewerPhase
				child.requiredReviewMissing = parent.requiredReviewMissing
				child.reviewerPlanOwned = parent.reviewerPlanOwned
				child.reviewersInPlan = parent.reviewersInPlan
				selected := prior
				// Parent roles describe the parent task, not each child's purpose.
				// Reviewer lists supply their role explicitly for every phase.
				child, err := ResolveRole(child)
				if parent.omittedReviewStages[id] {
					err = errors.New("retained required review stage is missing or changed")
				}
				if err == nil && child.requiredReviewMissing && child.Invocation.Skill != "dk-workflows:dk-pr-reviewers-run" &&
					(child.Role != "reviewer" || e.isController(child) || isComposite(child.Invocation.Skill)) {
					err = errors.New("retained required reviewer must complete before dependent plan work")
				}
				if err == nil {
					selected, err = selectTaskDependencies(child, reviewerPredecessors(parent, child, prior))
				}
				if err == nil && e.Dependencies != nil {
					selected, err = e.Dependencies(child, selected)
				}
				if err == nil {
					for _, dependency := range selected {
						if !outcomeSatisfied(dependency) && !dependency.Optional {
							err = fmt.Errorf("blocked by dependency %s", dependency.ID)
							break
						}
					}
				}
				var o Outcome
				if pinErr := changed[id]; pinErr != nil {
					o, err = blockedIntegration(id, pinErr), pinErr
				}
				if err == nil && parent.reviewersInPlan && verificationSlot(parent, call) {
					discovery := append(append([]Outcome{}, parent.incomingStart...), prior...)
					o, rejected, err = e.verifyIncoming(integrateOutcomes(ctx, discovery), parent, child, discovery, ancestors)
				} else if err == nil {
					if child.incomingResults != nil {
						selected = child.incomingResults
					}
					child = child.withControllerEvidence("previous", dependencyOutcomes(selected))
					o, err = e.execute(integrateOutcomes(ctx, selected), child, ancestors)
				}
				o.ID = id
				o.Optional = optionalTask(call, err) && !errors.Is(err, errDecisionQuestions)
				o.configuredReview = role == "reviewer" || call.Skill == "dk-workflows:dk-pr-reviewers-run"
				if err != nil {
					o.Complete = false
					o.Error = err.Error()
					if e.Lifecycle != nil && o.State == "" {
						o.State = "blocked"
					}
				}
				outcomes[n] = o
				if !o.Optional && (err != nil || !outcomeSatisfied(o)) {
					if err == nil {
						err = errors.New("required task is incomplete")
					}
					failures[n] = fmt.Errorf("%s: %w", id, err)
				}
			}()
		}
		wg.Wait()
		if len(rejected) > 0 {
			all = projectRejectedFindings(all, rejected)
			copy(parent.incomingStart, projectRejectedFindings(parent.incomingStart, rejected))
		}
		if parent.compareBeforeFix && index == 0 && role == "" && parent.Invocation.Skill == fixOwner && e.fixDecisions != nil {
			if len(outcomes) != 1 || !outcomeSatisfied(outcomes[0]) {
				return append(all, outcomes...), errors.Join(errors.New("fix comparison incomplete"), errors.Join(failures...))
			}
			checked, err := e.fixDecisions(ctx, parent, &outcomes[0])
			if err != nil {
				return append(append(all, outcomes...), checked), err
			}
			outcomes[0].reconciledDecisions = checked.reconciledDecisions
		}
		ctx = advanceDecisions(ctx, outcomes)
		all = append(all, outcomes...)
		for n, call := range group {
			delete(changed, e.integrationChildID(parent, call, index+n))
		}
		index += len(group)
		var errs []error
		for _, err := range failures {
			if err != nil {
				errs = append(errs, err)
			}
		}
		groupErrors = append(groupErrors, errs...)
		// The editor and verifier completed. Pause subsequent finalizers
		// until the owning fix cycle commits, publishes and rechecks the source.
		if parent.selectedFinalizer {
			for n := range outcomes {
				if verifiedProseEdit(outcomes[n]).ID != "" {
					all[len(all)-len(outcomes)+n].awaitingPublication = true
					return all, errors.Join(ci.ErrImplementationRound, errors.Join(groupErrors...))
				}
			}
		}
		if len(errs) > 0 && !scoped {
			return all, errors.Join(groupErrors...)
		}
	}
	var removedSlots []string
	for id := range changed {
		removedSlots = append(removedSlots, id)
	}
	sort.Strings(removedSlots)
	for _, id := range removedSlots {
		all = append(all, blockedIntegration(id, changed[id]))
		groupErrors = append(groupErrors, fmt.Errorf("%s: %w", id, changed[id]))
	}
	return all, errors.Join(groupErrors...)
}

// Cache inputs represent the outcome, not whether this invocation reused it.
func dependencyOutcomes(outcomes []Outcome) []any {
	result := make([]any, 0, len(outcomes))
	for _, o := range outcomes {
		report := dependencyReport(o)
		item := value.Map{"id": o.ID, "complete": o.Complete, "report": report, "evidence": o.Evidence, "error": o.Error}
		if o.Historical {
			item["historical"] = true
		}
		result = append(result, item)
	}
	return result
}

// Only engine aggregates contain typed Outcome children. A native leaf's
// extension fields, including report.tasks, remain substantive report data.
func phaseDependencyReport(report value.Map) value.Map {
	children, ok := report["tasks"].([]Outcome)
	if !ok {
		return report
	}
	stable := make([]Outcome, len(children))
	for n, child := range children {
		child.Reused = false
		child.Report = dependencyReport(child)
		stable[n] = child
	}
	projected := value.Map{}
	for k, v := range report {
		projected[k] = v
	}
	projected["tasks"] = stable
	return projected
}

func dependencyReport(out Outcome) value.Map {
	report := phaseDependencyReport(out.Report)
	if out.LiveCheck != "ci" {
		return report
	}
	// Only the controller-owned CI gate has polling metadata. Native reports,
	// including fields with the same names, remain substantive evidence.
	projected := value.Merge(report, value.Map{})
	if ci := value.Obj(projected["ci"]); ci != nil {
		if observation := value.Obj(ci["observation"]); observation != nil {
			delete(observation, "elapsed_seconds")
			delete(observation, "remaining_seconds")
		}
	}
	return projected
}

func aggregate(id string, outcomes []Outcome) Outcome {
	complete := true
	historical := false
	var findings []any
	var integrationUses []integrationUse
	for _, o := range outcomes {
		if outcomeSatisfied(o) {
			integrationUses = mergeIntegrationUses(integrationUses, o.Integrations)
		}
		historical = historical || o.Historical
		if !outcomeSatisfied(o) && !o.Optional {
			complete = false
		}
		findings = append(findings, value.List(o.Report["findings"])...)
	}
	if findings == nil {
		findings = []any{}
	}
	return Outcome{ID: id, Complete: complete, Historical: historical, Integrations: integrationUses, Report: value.Map{"complete": complete, "findings": findings, "tasks": outcomes}}
}

// Ownership uses stable numeric IDs; account names are display metadata only.
func Route(authorID int, host string, activeID int, personal []any) (string, error) {
	if authorID <= 0 || activeID <= 0 {
		return "", errors.New("verified numeric GitHub identities required")
	}
	own := authorID == activeID
	for _, raw := range personal {
		a := value.Obj(raw)
		if strings.EqualFold(value.String(a["host"]), host) && value.Equal(a["id"], authorID) {
			own = true
		}
	}
	if own {
		return "own_pr", nil
	}
	return "other_pr", nil
}
func SortedIDs(outcomes []Outcome) []string {
	ids := make([]string, len(outcomes))
	for i, o := range outcomes {
		ids[i] = o.ID
	}
	sort.Strings(ids)
	return ids
}

func outcomeSatisfied(out Outcome) bool {
	if !out.Complete || out.Error != "" {
		return false
	}
	switch out.State {
	case "blocked", "interrupted", "failed", "canceled":
		return false
	}
	return true
}
