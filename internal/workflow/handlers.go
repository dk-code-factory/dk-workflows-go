package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/issues"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Runtime struct {
	initialLifecycle          func(context.Context) (github.LifecyclePin, error)
	initialPublicationFault   func(string) error // fixture-only native/journal boundaries
	commitPlanningFault       func(string, gitstate.CommitPlan) error
	integrationFault          func(string) error // fixture-only interruption at controller effect boundaries
	Engine                    *Engine
	API                       github.API
	Web                       github.AutomatedComments
	Locations                 storage.Locations
	Repository, PR, Directory string
	DecisionWorker            *DecisionInvestigator
	Workspace                 *gitstate.Workspace
	Effects                   *tasks.Store
	Validation                *ValidationBroker

	// DevelopmentRepository preserves the immutable pre-PR settings scope when
	// an originless checkout acquires a canonical PR runtime binding.
	DevelopmentRepository string
}

func (r *Runtime) Bind() {
	r.Engine.FixPlan = r.fixPlan
	r.Engine.fixDecisions = r.coordinateDecisions
	r.Engine.serviceDelivery = r.serviceDelivery
	r.Engine.finishFix = r.finishFix
	r.Engine.mergeAfter = r.mergeAfter
	r.Engine.Finalize = r.selectedFinalizer

	r.Engine.Workspace = r.Workspace
	r.Engine.BeforeWorkspace = func(ctx context.Context, request Request) error {
		if r.Workspace == nil || r.PR == "" || ctx.Value(integrationRepairKey{}) == true {
			return nil
		}

		if isComposite(request.Invocation.Skill) {
			ctx = context.WithValue(ctx, integrationDeferRepairKey{}, true)
		}
		_, err := r.ReconcileExternal(ctx, "semantic", request)
		var scoped *integrationBlockedError
		if isComposite(request.Invocation.Skill) && errors.As(err, &scoped) {
			return nil
		}
		return err
	}

	r.Engine.ReconcileEffects = r.ReconcileImplementationEffects
	r.Engine.PolicyDirectory = r.Directory
	r.Engine.ValidationCapture = r.captureValidation
	if r.Engine.Handlers == nil {
		r.Engine.Handlers = map[string]Handler{}
	}
	r.Engine.Handlers["dk-workflows:dk-pr-iter"] = r.route
	for _, provider := range []string{incomingProvider, issueProvider, legacyProvider, manualProvider} {
		r.Engine.Handlers[provider] = r.incomingAlternatives
	}
	r.Engine.Handlers["dk-workflows:dk-pr-feedback-read"] = r.feedback
	r.Engine.Handlers[publishSkill] = r.publishPR
	r.Engine.Handlers[postReviewSkill] = r.publishPR
	r.Engine.Handlers["dk-workflows:dk-pr-feedback-address"] = r.addressFeedback
	r.Engine.Handlers["dk-workflows:dk-config"] = r.configuration
	r.Engine.Handlers["dk-workflows:dk-repo-onboard"] = r.setup
	r.Engine.Handlers["dk-workflows:dk-preferences"] = r.preference
	r.Engine.Handlers["dk-workflows:dk-ci"] = r.waitCI
	r.Engine.Handlers[ciFlakesSkill] = r.flakeEvidence
	r.Engine.Handlers["dk-workflows:dk-ci-approve"] = r.approveForkCI
	r.Engine.BeginIncomingReview = r.beginIncomingReview
	r.Engine.IncomingFollowups = r.followups
	r.Engine.Handlers[config.ValidationSkill] = r.runValidation
	r.Engine.Handlers[config.RepoDecisions] = r.decisions
	r.Engine.Handlers[prDecisionSkill] = r.prDecisions
	r.Engine.Handlers[approverSkill] = r.selectApprovers
	r.Engine.BeforeLeaf = r.beforeStageLeaf
	r.Engine.AfterLeaf = r.afterStageLeaf
}

func (r *Runtime) beforeStageLeaf(ctx context.Context, request Request) (Request, error) {
	if original := r.originalComparisonRuntime(request); original != nil {
		return original.beforeStageLeaf(ctx, request)
	}
	request, err := r.attachDevelopment(ctx, request)
	if err != nil {
		return request, err
	}
	request, err = r.RefreshStageContext(ctx, request)
	if err != nil {
		return request, err
	}
	if request.Role == "implementation" || request.Role == "coding" {
		historical, readErr := completedFixImplementation(ctx, request, r.Effects)
		if readErr != nil {
			return request, readErr
		}
		if historical {
			err = r.inspectCIRound(ctx, request)
		} else {
			err = r.requireCIRound(ctx, request)
		}
		if err != nil {
			return request, err
		}
	}
	request, err = r.RefreshSetupContext(ctx, request)
	if err != nil {
		return request, err
	}
	request, err = r.beforeDecisionLeaf(ctx, request)
	if err != nil {
		return request, err
	}
	if request.Invocation.Skill == issues.Skill && !request.retainedCompletionCheck {
		return r.bindIssue(ctx, request)
	}
	if r.PR != "" && standaloneDescription(request) {
		return r.bindDescription(ctx, request)
	}
	if request.Invocation.Skill == partitionSkill && r.PR != "" {
		return bindPartition(request), nil
	}
	if r.PR != "" && request.Invocation.Skill == config.Simplifier && !request.retainedCompletionCheck {
		return r.bindSimplification(request)
	}
	return r.bindPublishedReview(ctx, request)
}

func (r *Runtime) afterStageLeaf(ctx context.Context, request Request, out Outcome) (Outcome, error) {
	if original := r.originalComparisonRuntime(request); original != nil {
		return original.afterStageLeaf(ctx, request, out)
	}
	if (request.Role == "implementation" || request.Role == "coding") && r.Engine != nil && r.Engine.DevelopmentGate != nil {
		if err := r.Engine.DevelopmentGate(ctx, request); err != nil {
			out.Complete = false
			return out, err
		}
	}
	if _, err := r.attachDevelopment(ctx, request); err != nil {
		out.Complete, out.State = false, "blocked"
		out.Report = value.Merge(out.Report, value.Map{"complete": false, "freshness": "needs-refresh"})
		return out, err
	}
	refreshed, refreshErr := r.RefreshStageContext(ctx, request)
	if refreshErr == nil && request.Invocation.Skill == partitionSkill && !value.Equal(refreshed.Inputs["pr_partition"], request.Inputs["pr_partition"]) {
		return needsRefresh(request.ID, errors.New("partition evidence changed"))
	}
	if err := refreshErr; err != nil {
		out.Complete, out.State = false, "blocked"
		out.Report = value.Merge(out.Report, value.Map{"complete": false, "freshness": "needs-refresh", "lifecycle": github.LifecycleDisposition(err)})
		return out, err
	}
	fresh, err := r.RefreshSetupContext(ctx, request)
	if err != nil || !value.Equal(fresh.Inputs["repository_setup"], request.Inputs["repository_setup"]) {
		out.Complete = false
		out.State = "blocked"
		return out, errors.Join(err, errors.New("selected repository setup changed before acceptance; needs-refresh"))
	}
	if r.PR != "" && request.Invocation.Skill == config.Simplifier && !request.retainedCompletionCheck && out.Complete {
		if err := r.checkSimplification(ctx, request, out.Report); err != nil {
			return needsRefresh(request.ID, err)
		}
	}
	if request.Invocation.Skill == issues.Skill && !request.retainedCompletionCheck && out.Complete {
		current, err := r.issueContext(ctx, request)
		if err != nil || !request.hasControllerEvidence("issue_draft") || !value.Equal(current, request.Inputs["issue_draft"]) {
			return needsRefresh(request.ID, errors.Join(err, errors.New("issue draft context changed")))
		}
		if err = issues.ValidateFields(value.Obj(out.Report["fields"])); err != nil {
			return needsRefresh(request.ID, err)
		}
		selector := value.Obj(request.Inputs["issue"])
		if selector == nil {
			selector = value.Map{}
		}
		out.Report = value.Merge(out.Report, value.Map{})
		out.Report["issue_change"] = value.Map{"issue": selector, "context": current["context"], "fields": out.Report["fields"]}
	}
	if r.PR != "" && request.Inputs["description_feedback"] != nil && out.Complete && !request.retainedCompletionCheck {
		current := value.Obj(refreshed.Inputs["description_current"])
		if !value.Equal(current, request.Inputs["description_current"]) || !value.Equal(refreshed.Inputs["description_feedback"], request.Inputs["description_feedback"]) {
			return needsRefresh(request.ID, errors.New("description evidence changed during finalization"))
		}
		if request.Invocation.Skill == descriptionSkill {
			if err := validateDraft(current, out.Report); err != nil {
				return needsRefresh(request.ID, err)
			}
		}
	}
	if r.PR != "" && standaloneDescription(request) && out.Complete {
		current, err := r.descriptionInputs(ctx, request.Invocation.Options)
		if err != nil || !value.Equal(current, request.Inputs["pr_description"]) {
			return needsRefresh(request.ID, errors.Join(err, errors.New("description inputs changed")))
		}
		if err := validateDraft(current, out.Report); err != nil {
			return needsRefresh(request.ID, err)
		}
		out.Report = value.Merge(out.Report, value.Map{"description_context": current["context"]})
	}
	return r.afterDecisionLeaf(ctx, request, out)
}

// ObserveBoundary is shared by current native/CI controllers and future edit
// and readiness controllers. An accepted Request enters the gated integration
// controller. Each caller effect still needs its own current boundary checks.
func (r *Runtime) ObserveBoundary(ctx context.Context, boundary string, requests ...Request) (pin github.LifecyclePin, err error) {
	if err := checkDevelopmentStop(ctx, requests...); err != nil {
		return github.LifecyclePin{}, err
	}
	defer func() { err = observeDevelopmentStop(ctx, err) }()
	if r.Workspace != nil && len(requests) > 0 && r.PR != "" {
		if _, err := r.ReconcileExternal(ctx, boundary, requests[0]); err != nil {
			return github.LifecyclePin{}, err
		}
	}
	workspaceBoundary := "admission"
	switch boundary {
	case "ci":
		workspaceBoundary = "validation"
	case "publication", "mark-ready":
		workspaceBoundary = "publication"
	case "editing":
		workspaceBoundary = "editing"
	}
	if err := r.CheckWorkspace(ctx, workspaceBoundary); err != nil {
		return github.LifecyclePin{}, err
	}
	switch boundary {
	case "semantic", "ci", "publication", "editing", "mark-ready":
	default:
		return github.LifecyclePin{}, errors.New("unknown lifecycle boundary")
	}
	pin, err = github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err == nil && (boundary == "editing" || boundary == "mark-ready") {
		err = github.RequireWriteAccess(ctx, r.API, pin.Pull)
	}
	return pin, err
}

func (r *Runtime) CheckBoundary(ctx context.Context, boundary string, pin github.LifecyclePin, requests ...Request) error {
	current, err := r.ObserveBoundary(ctx, boundary, requests...)
	if err != nil {
		return err
	}
	if len(requests) > 0 && (boundary == "editing" || boundary == "semantic") {
		request := requests[0]
		return pin.Check(current, inputSelected(request, "head"), inputSelected(request, "base"), inputSelected(request, "target"))
	}
	return pin.Check(current, true, true, true)
}

// RefreshStageContext reads only consumed live PR fields. Head/base are included
// by default; explicit input selections can omit them for source-local analysis.
// Feedback selection uses the complete paginated conversation/thread collector.
func (r *Runtime) RefreshStageContext(ctx context.Context, request Request) (Request, error) {
	if r.PR != "" && r.Workspace != nil && ctx.Value(integrationRepairKey{}) != true {
		if _, err := r.ReconcileExternal(ctx, "semantic", request); err != nil {
			return request, err
		}
	}
	if err := r.CheckWorkspace(ctx, "admission"); err != nil {
		return request, err
	}
	if r.PR == "" {
		return request, nil
	}
	inputs := value.Merge(request.Inputs, value.Map{})
	if request.Invocation.Skill == partitionSkill {
		snapshot, err := r.partitionContext(ctx, request.Invocation.Options)
		if err != nil {
			return request, err
		}
		inputs["pr_partition"] = snapshot
	}
	_, hadFeedback := inputs["feedback"]
	feedbackSelected := hadFeedback || request.Binding != nil && request.Binding.Inputs != nil && inputSelected(request, "feedback")
	if policy := value.Obj(inputs["feedback_policy"]); policy != nil {
		fresh, err := r.feedbackPolicy(value.String(policy["skill"]), value.Obj(policy["options"]), value.Obj(policy["behavior"]), value.String(policy["additional_instructions"]))
		if err != nil {
			return request, err
		}
		inputs["feedback_policy"] = fresh
	}
	var seriesPin *github.LifecyclePin
	if _, selected := inputs["commit_series"]; selected {
		rules, governing, err := r.scopedCommitSettings(request.cleanupOptions)
		if err != nil {
			return request, err
		}
		pin, err := r.ObserveBoundary(ctx, "semantic", request)
		if err != nil {
			return request, err
		}
		head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
		if err != nil {
			return request, err
		}
		seriesPin = &pin
		series, err := gitstate.ValidateCommitSeries(ctx, r.Directory, pin.Pull.BaseTip, head, rules)
		if err != nil {
			return request, err
		}
		if request.cleanupOptions != nil {
			if head != pin.Pull.Head {
				return request, errors.New("cleanup head no longer published")
			}
			if err = gitstate.AttachCleanupPatches(ctx, r.Directory, series); err != nil {
				return request, err
			}
		}
		inputs["commit_series"], inputs["commit_policy"], inputs["series_digest"] = series, governing, value.MustDigest(series)
	}
	if _, selected := inputs["description_feedback"]; selected {
		items, err := r.currentFeedbackItems(ctx)
		if err != nil {
			return request, err
		}
		inputs["description_feedback"] = items
		inputs["description_current"], err = r.currentDescription(ctx, request)
		if err != nil {
			return request, err
		}
	}
	if item := value.Obj(inputs["feedback_item"]); item != nil {
		fresh, err := r.currentFeedbackItem(ctx, value.String(item["id"]))
		if err != nil {
			return request, err
		}
		inputs["feedback_item"] = fresh
	}
	head, base, target := inputSelected(request, "head"), inputSelected(request, "base"), inputSelected(request, "target")
	// Consumed conversation snapshots carry all three pins. Their consistency
	// remains strict even if individual pin fields were omitted from the binding.
	review, err := externalReviewProof(request)
	if err != nil {
		return request, err
	}
	if feedbackSelected || seriesPin != nil || review.Identity != "" {
		head, base, target = true, true, true
	}
	pin, err := github.ObserveSelectedLifecycle(ctx, r.API, r.Repository, r.PR, head, base, target)
	if err != nil {
		return request, err
	}
	if request.lifecycle != nil {
		if err := request.lifecycle.Check(pin, head, base, target); err != nil {
			return request, err
		}
	} else {
		request.lifecycle = &pin
	}
	if seriesPin != nil {
		if err := seriesPin.Check(pin, true, true, true); err != nil {
			return request, err
		}
	}
	if feedbackSelected {
		out, err := r.feedback(ctx, request)
		if err != nil {
			return request, err
		}
		inputs["feedback"] = out.Report["conversation"]
		current, err := r.ObserveBoundary(ctx, "semantic", request)
		if err != nil {
			return request, err
		}
		if err := pin.Check(current, true, true, true); err != nil {
			return request, err
		}
	}
	if head || base || target {
		p := pin.Pull
		pins := value.Map{"head": p.Head, "base": p.Base, "target": p.BaseTip}
		if feedbackSelected {
			feedback := value.Obj(inputs["feedback"])
			if feedback["head"] != p.Head || feedback["base"] != p.Base || feedback["target"] != p.BaseTip {
				return request, errors.New("PR changed between feedback and stage capture; stage needs-refresh")
			}
		}
		for key, v := range pins {
			if inputSelected(request, key) {
				inputs[key] = v
			}
		}
	}
	request.Inputs = inputs
	for _, key := range []string{"head", "base", "target"} {
		if inputSelected(request, key) {
			request = request.withControllerEvidence(key, inputs[key])
		}
	}
	return request, nil
}

func (r *Runtime) RefreshConsumedContext(ctx context.Context, request Request) (Request, error) {
	if err := checkIntegrationProofs(ctx, request.integrationBroker, request.integrationUses); err != nil {
		return request, err
	}
	if original := r.originalComparisonRuntime(request); original != nil {
		return original.RefreshConsumedContext(ctx, request)
	}
	if (request.Role == "implementation" || request.Role == "coding") && r.Engine != nil && r.Engine.DevelopmentGate != nil {
		if err := r.Engine.DevelopmentGate(ctx, request); err != nil {
			return request, err
		}
	}
	request, err := r.attachDevelopment(ctx, request)
	if err != nil {
		return request, err
	}
	request, err = r.RefreshStageContext(ctx, request)
	if err != nil {
		return request, err
	}
	request, err = r.RefreshSetupContext(ctx, request)
	if err != nil {
		return request, err
	}
	request, err = r.RefreshDecisionContext(ctx, request)
	if err != nil {
		return request, err
	}
	if request.Invocation.Skill == issues.Skill && request.Inputs["issue_draft"] != nil {
		snapshot, err := r.issueContext(ctx, request)
		if err != nil {
			return request, err
		}
		request.Inputs["issue_draft"] = snapshot
	}
	// Historical finalizers have their own description_current evidence.
	// Refresh only a standalone assignment that consumed this snapshot.
	if r.PR != "" && request.Invocation.Skill == descriptionSkill && request.Inputs["pr_description"] != nil {
		inputs, err := r.descriptionInputs(ctx, request.Invocation.Options)
		if err != nil {
			return request, err
		}
		request.Inputs["pr_description"] = inputs
	}
	return r.bindPublishedReview(ctx, request)
}
func (r *Runtime) waitCI(ctx context.Context, request Request) (Outcome, error) {
	return r.waitCIRepairRounds(ctx, request)
}
func (r *Runtime) observeCI(ctx context.Context, request Request) (Outcome, error) {
	request, e := r.attachDevelopment(ctx, request)
	if e != nil {
		return Outcome{}, e
	}
	round, e := r.developmentCIRound(ctx, request)
	if e != nil {
		return Outcome{}, e
	}
	if raw, supplied := request.Inputs["retry_denied"]; supplied {
		if _, ok := raw.(bool); !ok {
			return Outcome{}, errors.New("retry_denied must be a boolean")
		}
	}
	if raw, supplied := request.Inputs["flake_options"]; supplied {
		request.flakeOptions = value.Obj(raw)
		if request.flakeOptions == nil {
			return Outcome{}, errors.New("flake_options must be an object")
		}
		if _, err := r.Engine.Config.Effective(ciFlakesSkill, r.Repository, r.Engine.Upstream, request.flakeOptions); err != nil {
			return Outcome{}, err
		}
	}
	rerun, supplied := request.Inputs["rerun_operation"]
	if supplied && !value.Text(rerun) {
		return Outcome{}, errors.New("rerun_operation must identify a private publication")
	}
	return r.pollCI(ctx, request, round, value.String(rerun), nil)
}

var errSkippedCI = errors.New("CI readiness requires successful current checks; skipped checks lack required-check disposition")

// WaitCI observes only. It never schedules repair or requests a rerun.
func (r *Runtime) WaitCI(ctx context.Context, head, rerun string, options value.Map, retry bool, progress func(value.Map)) (value.Map, error) {
	return r.WaitCIWithFlakes(ctx, head, rerun, options, nil, retry, progress)
}
func (r *Runtime) WaitCIWithFlakes(ctx context.Context, head, rerun string, options, flakes value.Map, retry bool, progress func(value.Map)) (value.Map, error) {
	if flakes != nil {
		if _, err := r.Engine.Config.Effective(ciFlakesSkill, r.Repository, r.Engine.Upstream, flakes); err != nil {
			return nil, err
		}
	}
	if !publicationSHA.MatchString(head) {
		return nil, errors.New("CI wait requires a full lowercase head SHA")
	}
	request := Request{flakeOptions: flakes, ID: "ci-wait", policyRoot: "ci-wait", Inputs: value.Map{"head": head, "retry_denied": retry}, Invocation: config.Invocation{Skill: "dk-workflows:dk-ci", Options: options}}
	out, err := r.pollCI(ctx, request, false, rerun, progress)
	report := value.Obj(out.Report["ci"])
	if report == nil {
		report = out.Report
	}
	if errors.Is(err, errSkippedCI) && report["result"] == "success" {
		// Standalone observation accepts skipped checks but grants no readiness.
		report["ready"] = false
		err = nil
	}
	if report["result"] == "known_flakes" {
		err = nil
	}
	return report, err
}

func (r *Runtime) pollCI(ctx context.Context, request Request, round bool, rerun string, progress func(value.Map)) (Outcome, error) {
	pin, e := ci.ReadMetadata(r.Locations, r.Directory, r.Repository, r.PR, value.Bool(request.Inputs["retry_denied"]), func() (github.LifecyclePin, error) {
		return r.ObserveBoundary(ctx, "ci", request)
	})
	if e != nil {
		return Outcome{}, e
	}
	p := pin.Pull
	if expected := value.String(request.Inputs["head"]); expected != "" && expected != p.Head {
		return Outcome{ID: request.ID, Report: value.Map{"result": "head_changed", "head": expected, "actual_head": p.Head, "checks": []any{}}}, errors.New("PR head changed before CI observation")
	}
	o, waitOptions, e := r.openCIObservation(request, p, rerun)
	waitOptions.Progress = progress
	if e != nil {
		return Outcome{}, e
	}
	defer o.Close()
	round = round || o.Current["round"] != nil
	var changedHead string
	checkPin := func(call context.Context) error {
		current, err := r.ObserveBoundary(call, "ci", request)
		if err != nil {
			return err
		}
		err = pin.Check(current, true, true, true)
		if err != nil && github.LifecycleDisposition(err)["code"] == "head_changed" {
			changedHead = current.Pull.Head
		}
		return err
	}
	result, e := ci.Wait(ctx, o, func(ctx context.Context) (value.Map, error) {
		call, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if e := checkPin(call); e != nil {
			return nil, e
		}
		snapshotter := github.CheckSnapshot
		if round {
			snapshotter = github.RoundSnapshot
		}
		snapshot, snapshotErr := snapshotter(call, r.API, p)
		boundaryErr := checkPin(call)
		if snapshotErr != nil || boundaryErr != nil || call.Err() != nil {
			return nil, errors.Join(snapshotErr, boundaryErr, call.Err())
		}
		return snapshot, nil
	}, waitOptions)
	if e != nil && changedHead != "" {
		return Outcome{ID: request.ID, State: "blocked", Report: value.Map{"result": "head_changed", "head": p.Head, "actual_head": changedHead, "checks": []any{}, "lifecycle": github.LifecycleDisposition(e)}}, e
	}
	if e != nil {
		return Outcome{ID: request.ID, State: "blocked", Report: value.Merge(result, value.Map{"complete": false, "lifecycle": github.LifecycleDisposition(e)})}, e
	}
	if progress != nil && (result["result"] == "success" || result["result"] == "failure") {
		progress(value.Map{"phase": "terminal", "head": p.Head, "raw_result": result["result"], "check_count": len(value.List(result["checks"])), "elapsed_seconds": value.Obj(result["observation"])["elapsed_seconds"]})
	}
	decision := ci.Evaluate(result, nil, nil, r.Repository, nil)
	if decision["result"] == "failure" {
		verified, verifyErr := ci.ClassifyTerminal(ctx, waitOptions.ClassificationTimeout, waitOptions.Progress, result, func(call context.Context) (value.Map, error) {
			reader := r.evidenceReader()
			primary, err := reader.observeRoundFlakes(call, request, pin, result)
			if err != nil || primary != nil {
				return primary, err
			}
			return reader.learnPRFlakes(call, request, pin, result)
		})
		if verified != nil {
			decision = verified
		}
		if verifyErr != nil {
			decision["flake_evidence_blocker"] = verifyErr.Error()
		}
	}
	if decision["result"] == "success" {
		verified, verifyErr := ci.ClassifyTerminal(ctx, waitOptions.ClassificationTimeout, progress, result, func(call context.Context) (value.Map, error) {
			reader := r.evidenceReader()
			learned, _ := reader.learnPRFlakes(call, request, pin, result)
			if err := ci.Phase(call, "verify successful checks"); err != nil {
				return nil, err
			}
			read := github.CheckSnapshot
			if round {
				read = github.RoundSnapshot
			}
			fresh, err := read(call, reader.API, p)
			if err != nil {
				return nil, err
			}
			if err = checkPin(call); err != nil {
				if changedHead != "" {
					return value.Map{"result": "head_changed", "raw_result": "success", "head": p.Head, "actual_head": changedHead, "checks": []any{}}, nil
				}
				return nil, err
			}
			if !sameFlakeRound(result, fresh) {
				return nil, errors.New("CI checks changed during success verification")
			}
			if learned != nil {
				decision["learning"] = learned["learning"]
			}
			return decision, nil
		})
		decision = verified
		if verifyErr != nil {
			if errors.Is(verifyErr, github.ErrAccessDenied) {
				verifyErr = errors.Join(verifyErr, o.Denied())
			}
			// This is a verification failure, not an observed failing job.
			return Outcome{ID: request.ID, State: "blocked", Report: decision}, verifyErr
		}
	}
	if decision["result"] == "timeout" {
		return Outcome{ID: request.ID, Report: decision}, errors.New("CI observation timed out")
	}
	// A standalone observation can complete with explicit exceptions while
	// retaining the raw failure. Development readiness requires actual success.
	if decision["result"] == "accepted_exceptions" && request.development == nil && request.ID != "" && request.ID == request.policyRoot {
		return complete(request, value.Map{"ci": decision, "ready": false}), nil
	}
	if decision["result"] != "success" {
		out := Outcome{ID: request.ID, Report: value.Merge(decision, value.Map{"ci": decision})}
		if decision["result"] == "known_flakes" {
			return out, errors.New("CI remains failed; exact known-flake evidence can support an authorized rerun")
		}
		return out, errors.New("CI requires current failure provenance and verified issue/exception classification")
	}
	// This gate has no required/optional-check policy proof. A skipped or neutral
	// check cannot stand in for a successful required check at admission.
	for _, raw := range value.List(decision["checks"]) {
		if value.Obj(raw)["bucket"] != "pass" {
			return Outcome{ID: request.ID, Report: decision}, errSkippedCI
		}
	}
	return complete(request, value.Map{"ci": decision}), nil
}
func complete(request Request, report value.Map) Outcome {
	return Outcome{ID: request.ID, Complete: true, Report: value.Merge(value.Map{"complete": true, "findings": []any{}, "evidence": []any{}}, report)}
}
func (r *Runtime) pull(ctx context.Context) (github.Pull, error) {
	if r.API == nil {
		return github.Pull{}, errors.New("native GitHub API unavailable")
	}
	return github.FetchLifecyclePull(ctx, r.API, r.Repository, r.PR)
}
func (r *Runtime) route(ctx context.Context, request Request) (Outcome, error) {
	pin, e := r.ObserveBoundary(ctx, "semantic")
	if e != nil {
		return Outcome{}, e
	}
	p := pin.Pull
	account, e := github.CurrentAccount(ctx, r.API)
	if e != nil {
		return Outcome{}, e
	}
	selected, _, invocation, e := r.ownershipInvocation(p.AuthorID, p.Host, account, request.Invocation.Options)
	if e != nil {
		return Outcome{}, e
	}
	if request.combinedMerge && invocation.Skill != incomingOwner && invocation.Skill != fixOwner {
		return Outcome{}, errors.New("combined merge requires a fix or incoming review route")
	}
	if request.Invocation.Instructions != "" && invocation.Instructions != request.Invocation.Instructions {
		if invocation.Instructions == "" {
			invocation.Instructions = request.Invocation.Instructions
		} else {
			invocation.Instructions = request.Invocation.Instructions + "\n\nAdditional route instructions\n" + invocation.Instructions
		}
	}
	inputs := value.Merge(request.Inputs, value.Map{"ownership": value.Map{"author_id": p.AuthorID, "active_id": account, "route": selected, "pr": p.URL}, "head": p.Head, "base": p.Base, "target": p.BaseTip})
	child := Request{ID: request.ID + "/" + selected, Invocation: invocation, Inputs: inputs, Binding: request.Binding, Validation: request.Validation, ValidationProfile: request.ValidationProfile, DecisionPolicies: request.DecisionPolicies, policyRoot: request.policyRoot, policyOrigins: append([]string{}, request.policyOrigins...)}
	child.controllerEvidence = request.controllerEvidence
	for _, key := range []string{"ownership", "head", "base", "target"} {
		child = child.withControllerEvidence(key, inputs[key])
	}
	child, err := r.attachDevelopment(ctx, child)
	if err != nil {
		return Outcome{}, err
	}
	return r.Engine.Execute(ctx, child)
}
func (r *Runtime) feedback(ctx context.Context, request Request) (Outcome, error) {
	p, e := r.pull(ctx)
	if e != nil {
		return Outcome{}, e
	}
	conversation, e := github.StableFeedback(ctx, r.API, p)
	if e != nil {
		return Outcome{}, e
	}
	fresh, e := r.pull(ctx)
	if e != nil {
		return Outcome{}, e
	}
	pin := github.LifecyclePin{Pull: p}
	if err := pin.Check(github.LifecyclePin{Pull: fresh}, true, true, true); err != nil {
		return Outcome{}, fmt.Errorf("PR changed while collecting feedback; retry a fresh snapshot: %w", err)
	}
	if p.Title != fresh.Title || p.Body != fresh.Body || p.AuthorID != fresh.AuthorID {
		return Outcome{}, errors.New("PR description or author changed during feedback collection")
	}
	conversation["pr"], conversation["head"], conversation["base"], conversation["target"] = p.URL, p.Head, p.Base, p.BaseTip
	suggestions, e := github.Suggestions(value.List(conversation["inline_comments"]), p)
	if e != nil {
		return Outcome{}, e
	}
	conversation["suggestions"] = value.Clone(suggestions)
	out := complete(request, value.Map{"pull_request": value.Map{"title": p.Title, "body": p.Body, "author_id": p.AuthorID}, "conversation": conversation, "evidence": []any{p.URL}, "fingerprint": value.MustDigest(conversation)})
	out.LiveCheck = "feedback"
	return out, nil
}
func (r *Runtime) configuration(ctx context.Context, request Request) (Outcome, error) {
	finish := func(report value.Map, err error) (Outcome, error) {
		out := complete(request, report)
		out.Complete, out.Report["complete"] = err == nil, err == nil
		return out, err
	}
	action := value.String(request.Inputs["action"])
	if action == "request" {
		return r.configurationRequest(ctx, request, nil)
	}
	if action == "admit" || action == "history" {
		a, err := config.DecodeAdmission(request.Inputs["admission"])
		if err != nil {
			return Outcome{}, err
		}
		if a.Scope != "" && a.Scope != r.Repository && a.Scope != r.Engine.Upstream {
			return Outcome{}, errors.New("configuration scope outside selected context")
		}
		if action == "history" {
			result, err := r.Engine.Config.AdmissionHistory(a.Scope, a.Domain, a.ID)
			return finish(value.Map{"configuration_history": result}, err)
		}
		if a.Request != request.Invocation.Instructions {
			return Outcome{}, errors.New("configuration admission must retain exact original invocation request")
		}
		if err := r.Engine.checkDecisionPolicies(ctx, request); err != nil {
			return Outcome{}, err
		}
		if err = r.Engine.Config.CheckAdmissionForPR(a, r.Repository, r.Engine.Upstream, r.Directory, r.PR); err != nil {
			return Outcome{}, err
		}
		result, err := r.Engine.Config.Admit(ctx, a)
		return finish(value.Map{"configuration": result}, err)
	}
	if action == "set" && request.Inputs["skill"] == config.RepoDecisions {
		scope := r.Repository
		if request.Inputs["scope"] == "user" {
			scope = ""
		} else if request.Inputs["scope"] != "repository" {
			return Outcome{}, errors.New("decision configuration scope must be user or repository")
		}
		result, err := r.Engine.Config.ConfigureDecisionOptions(ctx, scope, value.String(request.Inputs["expected"]), value.Obj(request.Inputs["options"]))
		return finish(value.Map{"configuration": result}, err)
	}
	if action != "" && action != "inspect" {
		return Outcome{}, errors.New("configuration writes require prepared request-bound configuration transaction")
	}
	skill := value.String(request.Inputs["skill"])
	if skill == "" {
		skill = request.Invocation.Skill
	}
	settings, e := r.Engine.Config.Effective(skill, r.Repository, r.Engine.Upstream, value.Obj(request.Inputs["options"]))
	if e != nil {
		return Outcome{}, e
	}
	return finish(value.Map{"configuration": settings}, ctx.Err())
}
func (r *Runtime) preference(ctx context.Context, request Request) (Outcome, error) {
	repository := r.Repository
	if !strings.HasPrefix(repository, "remote:") && !strings.HasPrefix(repository, "path:") {
		repository = "remote:" + repository
	}
	s, e := preferences.New(r.Locations, r.Directory, repository)
	if e != nil {
		return Outcome{}, e
	}
	settings, e := r.Engine.Config.Effective(request.Invocation.Skill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if e != nil {
		return Outcome{}, e
	}
	s.Defaults = value.List(settings.Options["default_applies_to"])
	var result value.Map
	switch action := value.String(request.Inputs["action"]); action {
	case "request":
		return r.configurationRequest(ctx, request, &s)
	case "", "list":
		result, e = s.List()
	case "show":
		result, e = s.Show(value.String(request.Inputs["id"]))
	case "render":
		if id := value.String(request.Inputs["id"]); id != "" {
			result, e = s.Show(id)
		} else {
			result, e = s.List()
		}
		if e == nil {
			markdown, err := preferences.Render(result)
			if err != nil {
				return Outcome{}, err
			}
			result = value.Map{"revision": result["revision"], "markdown": markdown}
		}
	case "resolve":
		result, e = s.Resolve(value.String(request.Inputs["mode"]), value.List(request.Inputs["paths"]))
	case "handoff":
		result, e = s.Handoff(value.String(request.Inputs["mode"]), value.List(request.Inputs["paths"]), request.Inputs["condition_context"], value.Obj(request.Inputs["previous_handoff"]), value.List(request.Inputs["decisions"]))
	case "prepare":
		result, e = s.Prepare(value.Obj(request.Inputs["changes"]))
	case "commit":
		return Outcome{}, errors.New("preference admission must be explicitly committed through the CLI with its retained revision")
	default:
		return Outcome{}, fmt.Errorf("unknown preference action %s", action)
	}
	if e != nil {
		return Outcome{}, e
	}
	switch value.String(request.Inputs["action"]) {
	case "", "list", "show":
		markdown, err := preferences.Render(result)
		if err != nil {
			return Outcome{}, err
		}
		result["markdown"] = markdown
	}
	outcome := complete(request, value.Map{"preferences": result})
	if result["complete"] == false {
		outcome.Complete = false
		outcome.Report["complete"] = false
	}
	return outcome, nil
}

// CheckWorkspace is also the gate for later deterministic validation, staging
// and publication controllers. It grants no effect or publication capability.
func (r *Runtime) CheckWorkspace(ctx context.Context, boundary string) error {
	if r.Workspace == nil {
		return nil
	}
	return r.Workspace.Check(ctx, boundary)
}

func (r *Runtime) setup(ctx context.Context, request Request) (Outcome, error) {
	inventory, err := r.Engine.Config.InspectSetup(ctx, r.Directory, r.Repository, r.Engine.Upstream, request.Validation)
	if err != nil {
		return Outcome{}, err
	}
	out := complete(request, value.Map{"setup": inventory.Reference(), "setup_expansion": "Read current full evidence with CLI setup or MCP inspect_setup; retained outcome contains original references only."})
	out.Complete = inventory.Complete
	out.Report["complete"] = inventory.Complete
	if !out.Complete {
		out.State = "blocked"
	}
	return out, nil
}
func (r *Runtime) RefreshSetupContext(ctx context.Context, request Request) (Request, error) {
	if r.Directory == "" {
		return request, nil
	}
	inventory, err := r.Engine.Config.InspectGoverningSetup(ctx, r.Directory, r.developmentRepository(), r.Engine.Upstream, request.Validation)
	if err != nil {
		return request, err
	}
	selected, err := setupProjection(ctx, inventory, r.Directory, request, sourcePaths(request), false)
	if err != nil {
		return request, err
	}
	request.Inputs = value.Merge(request.Inputs, value.Map{})
	if selected == nil {
		delete(request.Inputs, "repository_setup")
	} else {
		request.Inputs["repository_setup"] = selected
	}
	return request, nil
}
