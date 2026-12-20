package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/integrations"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func managesReadiness(original plugin.Input) bool {
	return original.Development != nil && original.Development.ManageReadiness && original.LinkedPR != ""
}

func readinessStale(err error) bool {
	var access *integrations.AccessError
	return errors.Is(err, errReadinessStale) || errors.As(err, &access) && access.Status == integrations.Drifted
}

func (r *Runtime) readinessPublisher(guard func(context.Context, value.Map, github.LifecyclePin, bool) error) publication.DraftPublisher {
	return publication.DraftPublisher{API: r.API, Repository: r.Repository, PR: r.PR, Guard: guard}
}

func (r *Runtime) readinessProjection(ctx context.Context, request Request, pin github.LifecyclePin, feedback bool, checkpoints value.Map) (value.Map, error) {
	if err := r.Workspace.Check(ctx, "publication"); err != nil {
		return nil, err
	}
	head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if err != nil || head != pin.Pull.Head {
		return nil, errors.Join(err, errors.New("readiness requires the current published head in the owned checkout"))
	}
	request, err = r.attachDevelopment(ctx, request)
	if err != nil {
		if errors.Is(err, errDevelopmentRequirementsChanged) {
			err = errors.Join(errReadinessStale, err)
		}
		return nil, err
	}
	ciMode, err := r.developmentCIRound(ctx, request)
	if err != nil {
		return nil, err
	}
	tree, err := cleanCandidateTree(ctx, r.Directory, head, !ciMode)
	if err != nil {
		return nil, err
	}
	if err = r.Engine.Config.CheckValidation(request.ValidationProfile, request.Validation); err != nil {
		return nil, err
	}
	if feedback {
		ctx = context.WithValue(ctx, feedbackCycleKey{}, true)
	}
	var local any
	if !ciMode {
		calls, err := r.localFixValidationRequests(request)
		if err != nil {
			return nil, err
		}
		captures := []string{}
		for _, selected := range calls {
			capture, err := r.captureValidation(context.WithValue(ctx, integrationRepairKey{}, true), selected)
			if err != nil {
				return nil, err
			}
			captures = append(captures, capture.Fingerprint)
		}
		local = captures
	}
	revision, err := r.fixRevisionAtPin(ctx, pin, request)
	if err != nil {
		return nil, err
	}
	snapshot, err := github.RoundSnapshot(ctx, r.API, pin.Pull)
	if err != nil {
		return nil, err
	}
	acceptedCI, err := r.verifyReadinessCheckpoints(ctx, checkpoints, request.ID)
	if err != nil {
		return nil, err
	}
	checks, err := ci.ReadinessEvidence(snapshot, ciMode, acceptedCI...)
	if err != nil {
		if errors.Is(err, ci.ErrReadinessChecks) {
			err = errors.Join(errReadinessStale, err)
		}
		return nil, err
	}
	iteration, err := r.Engine.Config.Effective("dk-workflows:dk-pr-iter", r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return nil, err
	}
	fix, err := config.ParseInvocation(value.Obj(iteration.Options["routes"])["own_pr"])
	if err != nil || fix.Skill != "dk-workflows:dk-pr-fix" {
		return nil, errors.Join(err, errors.New("ready requires the selected owning fix controller"))
	}
	fixing, err := r.Engine.Config.Effective(fix.Skill, r.Repository, r.Engine.Upstream, fix.Options)
	if err != nil {
		return nil, err
	}
	setup, err := r.RefreshSetupContext(ctx, request)
	if err != nil {
		return nil, err
	}
	fresh, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return nil, err
	}
	if err = pin.Check(fresh, true, true, true); err != nil {
		return nil, err
	}
	return value.Map{
		"revision": revision, "tree": tree, "checks": checks, "feedback": feedback, "local_validation": local,
		"governing": value.MustDigest(value.Map{
			"iteration": iteration, "fixing": fixing, "setup": setup.Inputs["repository_setup"],
			"development": request.development.payload(), "validation": request.ValidationProfile,
			"policies": request.DecisionPolicies, "title": pin.Pull.Title, "body": pin.Pull.Body,
		}),
	}, nil
}

// cleanCandidateTree binds the controller's in-place validation to committed
// bytes. Local recipes can consume ignored files, so they matter for local
// tree equivalence as well as staged, unstaged and untracked source changes.
func cleanCandidateTree(ctx context.Context, directory, head string, localValidation bool) (string, error) {
	args := []string{"--no-replace-objects", "status", "--porcelain=v1", "-z", "--untracked-files=normal"}
	if localValidation {
		args = append(args, "--ignored=matching")
	}
	state, err := tasks.Git(ctx, directory, args...)
	if err != nil {
		return "", err
	}
	if len(state) != 0 {
		return "", errors.Join(errReadinessStale, errors.New("validation or readiness requires the exact committed worktree"))
	}
	return gitstate.Resolve(ctx, directory, head, "tree")
}

func (r *Runtime) readinessPolicy(ctx context.Context, request Request, original plugin.Input, pin github.LifecyclePin, kind string, expected, approved value.Map) (func(context.Context) error, error) {
	request.ID = value.String(approved["request"]) + "/pr-iteration/readiness"
	request.policyOrigins = appendPolicyOrigins(request.policyOrigins, request.ID)
	request.Role = "implementation"
	action := policies.Action{Boundary: "ready", Changes: []policies.Change{}, Evidence: value.MustDigest(value.Map{"expected": expected, "approved": approved, "kind": kind})}
	proposed := map[string]string{}
	var err error
	if kind == publication.MarkReady {
		request, err = r.attachDevelopment(ctx, request)
		if err != nil {
			return nil, err
		}
		if request.DecisionPolicies != nil || original.SelectedPolicies != nil {
			action.Changes, proposed, err = r.publishedReadinessChanges(ctx, pin.Pull)
			if err != nil {
				return nil, err
			}
		}
	} else {
		action.Boundary = "publication"
		// Conversion invalidates a prior readiness result. It cannot depend on
		// that result's alternatives staying fresh. Its original scoped policy
		// and workflow stop still apply to this distinct metadata-only action.
		if original.SelectedPolicies != nil {
			control := r.Engine.Lifecycle
			id := value.String(approved["request"])
			request.development = &developmentAuthority{ID: id, Original: original, Control: control,
				Resolver: policies.Resolver{Locations: r.Locations, Repository: original.SelectedDevelopment.Repository, Upstream: original.SelectedDevelopment.Upstream, Directory: r.Directory},
				Current: func(ctx context.Context) error {
					return plugin.CheckDevelopmentIterationStop(ctx, control, id, original)
				},
			}
			// The original profile is handled below in its own repository scope.
			request.DecisionPolicies = nil
		}
	}
	request = r.bindActionGate(request, ctx)
	return r.prepareIntegrationAction(ctx, request, action, proposed, []policies.Change{})
}

func (r *Runtime) publishedReadinessChanges(ctx context.Context, p github.Pull) ([]policies.Change, map[string]string, error) {
	base, err := tasks.Git(ctx, r.Directory, "--no-replace-objects", "merge-base", p.Base, p.Head)
	if err != nil {
		return nil, nil, err
	}
	diff, err := tasks.Git(ctx, r.Directory, "--no-replace-objects", "diff-tree", "-r", "--no-commit-id", "--raw", "-z", "--no-abbrev", "-M", strings.TrimSpace(string(base)), p.Head)
	if err != nil {
		return nil, nil, err
	}
	entries := bytes.Split(bytes.TrimSuffix(diff, []byte{0}), []byte{0})
	result := []policies.Change{}
	proposed := map[string]string{}
	for len(entries) > 1 {
		fields := strings.Fields(string(entries[0]))
		if len(fields) != 5 || len(fields[4]) == 0 || len(result) >= 256 {
			return nil, nil, errors.New("readiness requires a bounded exact published change summary")
		}
		change := policies.Change{Path: string(entries[1])}
		entries = entries[2:]
		switch fields[4][0] {
		case 'A':
			change.Kind = "add"
		case 'D':
			change.Kind = "delete"
		case 'M', 'T':
			change.Kind = "modify"
		case 'R':
			if len(entries) == 0 {
				return nil, nil, errors.New("published rename target missing")
			}
			change.Kind, change.PreviousPath, change.Path = "rename", change.Path, string(entries[0])
			entries = entries[1:]
		default:
			return nil, nil, errors.New("unsupported published source change")
		}
		change.Before, change.BeforeMode, _, err = r.readinessBlob(ctx, fields[0], fields[2])
		if err != nil {
			return nil, nil, err
		}
		var content string
		change.After, change.AfterMode, content, err = r.readinessBlob(ctx, fields[1], fields[3])
		if err != nil {
			return nil, nil, err
		}
		if change.Kind == "modify" && change.Before == change.After && change.BeforeMode != change.AfterMode {
			change.Kind = "mode"
		}
		if change.After != "" {
			proposed[change.Path] = content
		}
		result = append(result, change)
	}
	return result, proposed, nil
}

func (r *Runtime) readinessBlob(ctx context.Context, mode, oid string) (string, uint32, string, error) {
	var perms uint32
	switch strings.TrimPrefix(mode, ":") {
	case "000000":
		return "", 0, "", nil
	case "100644", "120000":
		perms = 0644
	case "100755":
		perms = 0755
	default:
		return "", 0, "", errors.New("published change has an unsupported Git mode")
	}
	raw, err := tasks.Git(ctx, r.Directory, "--no-replace-objects", "cat-file", "blob", oid)
	if err != nil {
		return "", 0, "", err
	}
	return value.Hash(raw), perms, string(raw), nil
}

func (r *Runtime) prepareReadinessTransition(ctx context.Context, request Request, original plugin.Input, journal publication.Journal, pin github.LifecyclePin, state github.DraftState, kind string, approved value.Map) (value.Map, error) {
	if !managesReadiness(original) || original.LinkedPR != r.PR {
		return nil, errors.New("readiness transition lacks original workflow authority")
	}
	expected := publication.DraftExpected(pin, state)
	approved = value.Merge(approved, value.Map{"request": request.policyRoot, "authority": value.MustDigest(original.Development)})
	if approved["request"] == "" {
		approved["request"] = request.ID
	}
	// Keep the completed selection while an exact human answer is pending.
	// Preparing the journal records no dispatch intent or mutation.
	prepared, err := journal.Prepare(ctx, kind, r.PR, expected, approved)
	if err != nil {
		return nil, err
	}
	consume, err := r.readinessPolicy(ctx, request, original, pin, kind, expected, approved)
	if err != nil {
		return nil, err
	}
	p := r.readinessPublisher(func(ctx context.Context, operation value.Map, current github.LifecyclePin, _ bool) error {
		req := value.Obj(operation["request"])
		if !value.Equal(req["approved"], approved) || !value.Equal(req["expected"], expected) {
			return errors.New("prepared readiness transition changed")
		}
		if err := plugin.CheckDevelopmentIterationStop(ctx, r.Engine.Lifecycle, value.String(approved["request"]), original); err != nil {
			return err
		}
		if kind == publication.MarkReady {
			proof := value.Obj(approved["proof"])
			live, err := r.readinessProjection(ctx, request, current, value.Bool(proof["feedback"]), value.Obj(approved["checkpoints"]))
			if err != nil || !value.Equal(live, proof) {
				return errors.Join(err, errors.New("current readiness obligations changed"))
			}
		}
		return consume(ctx)
	})
	return journal.Execute(ctx, value.String(prepared["operation"]), p, false)
}

func (r *Runtime) reconcileReadiness(ctx context.Context, request Request, original plugin.Input) (Outcome, error) {
	if !managesReadiness(original) {
		return Outcome{}, nil
	}
	if r.Workspace == nil || original.LinkedPR != r.PR {
		return Outcome{}, errors.New("readiness reconciliation requires the associated managed workspace")
	}
	journal, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return Outcome{}, err
	}
	ops, err := journal.Operations(r.PR)
	if err != nil {
		return Outcome{}, err
	}
	var verified, prepared []value.Map
	for _, op := range ops {
		req := value.Obj(op["request"])
		if req["kind"] != publication.MarkReady && req["kind"] != publication.ConvertToDraft {
			continue
		}
		approved := value.Obj(req["approved"])
		if approved["request"] != request.ID || approved["authority"] != value.MustDigest(original.Development) {
			return Outcome{}, errors.New("readiness operation belongs to another workflow or authority")
		}
		if op["status"] == "pending" {
			// Resolve effect history before evaluating new work. Being verified
			// in the journal does not itself qualify the PR as currently ready.
			_, reconcileErr := journal.Execute(ctx, value.String(op["operation"]), r.readinessPublisher(func(context.Context, value.Map, github.LifecyclePin, bool) error { return nil }), true)
			fresh, err := journal.Load(value.String(op["operation"]))
			if err != nil || fresh["status"] != "verified" {
				return Outcome{}, errors.Join(reconcileErr, err)
			}
			fresh["operation"] = op["operation"]
			op = fresh
		}
		if req["kind"] == publication.MarkReady && op["status"] == "verified" {
			verified = append(verified, op)
		}
		if req["kind"] == publication.MarkReady && op["status"] == "prepared" {
			prepared = append(prepared, req)
		}
	}
	pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return Outcome{}, err
	}
	setupBlocked := plugin.DevelopmentSetupBlocksWork(ctx)
	if pin.Pull.Draft {
		if setupBlocked {
			return Outcome{}, nil
		}
		return r.resumePreparedReadiness(ctx, request, original, journal, pin, prepared)
	}
	state, err := github.ObserveDraftState(ctx, r.API, pin.Pull)
	if err != nil {
		return Outcome{}, err
	}
	for _, op := range verified {
		effect := value.Obj(op["receipt"])
		if effect["event"] != state.Latest().ID || effect["node"] != state.Node || effect["draft"] != false {
			continue
		}
		req := value.Obj(op["request"])
		expected, approved := value.Obj(req["expected"]), value.Obj(req["approved"])
		proof := value.Obj(approved["proof"])
		current := publication.DraftExpected(pin, state)
		prior := value.Merge(expected, value.Map{"event": state.Latest().ID, "draft": false})
		child, childErr := r.developmentIterationRequest(request)
		if childErr != nil {
			return Outcome{}, childErr
		}
		if value.Equal(current, prior) && effect["head"] == pin.Pull.Head && effect["base"] == pin.Pull.Base && effect["target"] == pin.Pull.BaseTip {
			if setupBlocked {
				return Outcome{}, nil
			}
			live, proofErr := r.readinessProjection(ctx, child, pin, value.Bool(proof["feedback"]), value.Obj(approved["checkpoints"]))
			if proofErr != nil && !readinessStale(proofErr) {
				return Outcome{}, proofErr
			}
			if proofErr == nil && value.Equal(live, proof) {
				if err = github.RequireWriteAccess(ctx, r.API, pin.Pull); err != nil {
					return Outcome{}, err
				}
				consume, err := r.readinessPolicy(ctx, child, original, pin, publication.MarkReady, expected, approved)
				if err == nil {
					err = consume(ctx)
				}
				if err == nil {
					return r.retainReadyDevelopment(ctx, request, value.Map{"pr": r.PR}, op)
				}
				var access *integrations.AccessError
				if errors.As(err, &access) && access.Status != integrations.Drifted {
					return Outcome{}, err
				}
			}
		}
		// A separately journaled re-draft is a new corrective operation. The
		// original ready send is never repeated, even on this same head.
		_, err = r.prepareReadinessTransition(ctx, child, original, journal, pin, state, publication.ConvertToDraft, value.Map{"prior_operation": op["operation_id"], "prior_event": effect["event"]})
		return Outcome{}, err
	}
	return Outcome{}, errors.New("ready PR has no transition attributable to this development workflow")
}

func (r *Runtime) resumePreparedReadiness(ctx context.Context, request Request, original plugin.Input, journal publication.Journal, pin github.LifecyclePin, prepared []value.Map) (Outcome, error) {
	if len(prepared) == 0 {
		return Outcome{}, nil
	}
	state, err := github.ObserveDraftState(ctx, r.API, pin.Pull)
	if err != nil {
		return Outcome{}, err
	}
	current := publication.DraftExpected(pin, state)
	child, err := r.developmentIterationRequest(request)
	if err != nil {
		return Outcome{}, err
	}
	for _, req := range prepared {
		if !value.Equal(current, req["expected"]) {
			continue
		}
		approved := value.Obj(req["approved"])
		proof := value.Obj(approved["proof"])
		live, err := r.readinessProjection(ctx, child, pin, value.Bool(proof["feedback"]), value.Obj(approved["checkpoints"]))
		if readinessStale(err) || err == nil && !value.Equal(live, proof) {
			continue
		}
		if err != nil {
			return Outcome{}, err
		}
		return r.dispatchDevelopmentReadiness(ctx, request, child, original, journal, pin, state, approved, value.Map{"pr": r.PR})
	}
	return Outcome{}, nil
}

func (r *Runtime) retainReadyDevelopment(ctx context.Context, request Request, iteration value.Map, operation value.Map) (Outcome, error) {
	if iteration == nil {
		iteration = value.Map{}
	}
	operationPath := operation["operation"]
	if operationPath == nil {
		operationPath = operation["operation_id"]
	}
	out := complete(request, value.Merge(iteration, value.Map{"iteration_complete": true, "ready": true, "readiness": value.Map{"operation": operationPath, "receipt": operation["receipt"]}}))
	raw, err := json.Marshal(complete(request, value.Map{"readiness": out.Report["readiness"]}))
	if err != nil {
		return Outcome{}, err
	}
	id := request.ID + "/readiness"
	identity := value.MustDigest(value.Map{"request": request.ID, "pr": r.PR, "kind": "readiness"})
	if _, err = r.Engine.Lifecycle.BeginObservation(ctx, id, identity, value.Map{"live_check": "readiness"}); err != nil {
		return Outcome{}, err
	}
	if err = r.Engine.Lifecycle.Finish(ctx, id, raw, true, false); err != nil {
		return Outcome{}, err
	}
	return out, nil
}

func (r *Runtime) markDevelopmentReady(ctx context.Context, request, child Request, original plugin.Input, out Outcome, report value.Map) (Outcome, error) {
	blocked := developmentBlocked(request, "readiness", report)
	if out.reviewRevision == "" || !currentFixReview(out) {
		return blocked, errors.New("ready requires current selected code review evidence")
	}
	pin, err := r.ObserveBoundary(ctx, "mark-ready", child)
	if err != nil {
		return blocked, err
	}
	if !pin.Pull.Draft {
		return blocked, errors.New("readiness requires a verified open draft")
	}
	checkpoints, err := r.readinessCheckpoints(ctx, out, child.ID)
	if err != nil {
		return blocked, err
	}
	proof, err := r.readinessProjection(ctx, child, pin, out.reviewFeedback, checkpoints)
	if err != nil || proof["revision"] != out.reviewRevision {
		return blocked, errors.Join(err, errors.New("selected obligations changed before readiness"))
	}
	state, err := github.ObserveDraftState(ctx, r.API, pin.Pull)
	if err != nil {
		return blocked, err
	}
	if correction, _ := ctx.Value(readinessValidationKey{}).(*readinessValidationCorrection); correction != nil &&
		(state.Latest().ID != correction.event || state.Node != correction.node || state.Viewer != correction.actor) {
		return blocked, errors.New("local validation correction no longer names the current draft")
	}
	journal, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return blocked, err
	}
	return r.dispatchDevelopmentReadiness(ctx, request, child, original, journal, pin, state, value.Map{"proof": proof, "checkpoints": checkpoints}, report)
}

func (r *Runtime) dispatchDevelopmentReadiness(ctx context.Context, request, child Request, original plugin.Input, journal publication.Journal, pin github.LifecyclePin, state github.DraftState, approved, report value.Map) (Outcome, error) {
	blocked := developmentBlocked(request, "readiness", value.Merge(value.Map{"ready": false, "iteration_complete": true}, report))
	op, err := r.prepareReadinessTransition(ctx, child, original, journal, pin, state, publication.MarkReady, approved)
	if err != nil {
		var failure *publication.Diagnostic
		if errors.As(err, &failure) && failure.Code == "publication_not_ready" {
			if retained, loadErr := journal.Load(failure.Operation); loadErr == nil && retained["status"] == "verified" {
				_, recoverErr := r.reconcileReadiness(ctx, request, original)
				err = errors.Join(err, recoverErr)
			}
		}
		return blocked, err
	}
	if op["status"] != "verified" {
		return blocked, fmt.Errorf("readiness transition status is %v", op["status"])
	}
	return r.retainReadyDevelopment(ctx, request, report, op)
}
