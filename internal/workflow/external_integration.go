package workflow

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type integrationMovementError struct{}

func (*integrationMovementError) Error() string {
	return "remote moved during locked source effect; reconcile outside edit locks"
}

type integrationRepairKey struct{}
type integrationDeferRepairKey struct{}
type integrationBlockedError struct {
	Plan  string
	Paths []string
	Cause error
}

func (e *integrationBlockedError) Error() string { return e.Cause.Error() }
func (e *integrationBlockedError) Unwrap() error { return e.Cause }
func integrationBlocked(plan gitstate.IntegrationPlan, err error) error {
	paths := []string{}
	for _, c := range plan.Conflicts {
		paths = append(paths, c.Path)
	}
	for _, c := range plan.Changes {
		paths = append(paths, c.Path)
	}
	return &integrationBlockedError{plan.ID, paths, err}
}
func integrationUnrelated(request Request, plan gitstate.IntegrationPlan) bool {
	if request.Binding == nil || request.Binding.Paths == nil || request.Binding.Inputs == nil || *request.Binding.Paths == nil || *request.Binding.Inputs == nil {
		return false
	}
	for _, input := range []string{"head", "base", "target", "feedback"} {
		if inputSelected(request, input) {
			return false
		}
	}
	affected := []string{}
	for _, c := range plan.Conflicts {
		affected = append(affected, c.Path)
	}
	for _, c := range plan.Changes {
		affected = append(affected, c.Path)
	}
	if len(affected) == 0 {
		return false
	}
	for _, path := range affected {
		for _, selected := range *request.Binding.Paths {
			if selected == path || strings.HasPrefix(path, selected+"/") || strings.HasPrefix(selected, path+"/") {
				return false
			}
		}
	}
	return true
}

func (r *Runtime) observeExternal(ctx context.Context) (github.LifecyclePin, error) {
	if r.PR == "" && r.initialLifecycle != nil {
		return r.initialLifecycle(ctx)
	}
	return github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
}

// ReconcileExternal is the shared controller boundary for editing, CI waiting,
// publication and readiness. The accepted Request supplies original policy and
// task authority; lifecycle observations alone never manufacture permission.
func (r *Runtime) ReconcileExternal(ctx context.Context, boundary string, request Request) (github.LifecyclePin, error) {
	pin, err := r.observeExternal(ctx)
	if err != nil {
		return pin, err
	}
	if g, ok := servicepolicy.Bound(ctx); ok && g.Incoming() {
		return pin, r.CheckWorkspace(ctx, "admission")
	}
	if r.Workspace == nil || ctx.Value(integrationRepairKey{}) == true {
		return pin, nil
	}
	if err = gitstate.ValidateWorkspaceEnvironment(); err != nil {
		return pin, err
	}
	if boundary != "editing" && boundary != "ci" && boundary != "publication" && boundary != "mark-ready" && boundary != "semantic" {
		return pin, errors.New("unknown integration boundary")
	}
	if request.ID == "" {
		return pin, errors.New("integration requires original accepted task authority")
	}
	if r.Engine != nil && r.Engine.Lifecycle != nil {
		if err = r.Engine.Lifecycle.InspectPolicies(ctx, func(m value.Map) error {
			if m["state"] == "canceled" {
				return errors.New("whole-workflow stop prevents integration")
			}
			return nil
		}); err != nil {
			return pin, err
		}
	}
	if err = github.RequireWriteAccess(ctx, r.API, pin.Pull); err != nil {
		return pin, err
	}
	// Recognize only the exact unchanged published series replaced by a proven
	// local authorized rewrite. New external pushes still follow integration.
	if accepted, e := r.acceptPublishedRewrite(ctx, request, pin); e != nil {
		return pin, e
	} else if accepted {
		if boundary != "editing" && boundary != "semantic" {
			return pin, errors.New("authorized local rewrite awaits separately leased publication before remote-dependent work")
		}
		return pin, nil
	}
	// A broker already holding physical edit locks must not enter integration
	// recursively. It still consumes this Request's live lifecycle authority and
	// proves current remote objects reachable; new movement pauses this effect
	// until the outer controller can integrate after the locks are released.
	if ctx.Value(sourceEffectLockedKey{}) == true {
		head, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
		if e != nil {
			return pin, e
		}
		for _, remote := range []string{pin.Pull.Head, pin.Pull.BaseTip} {
			if _, e = tasks.Git(ctx, r.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", remote, head); e != nil {
				return pin, &integrationMovementError{}
			}
		}
		return pin, nil
	}
	if deferred, e := r.deferCIRepairRouting(ctx, request); e != nil || deferred {
		return pin, e
	}
	if err = r.reconcileCIRepairs(ctx, request); err != nil {
		return pin, err
	}
	if err = r.reconcileIntegrationPublications(ctx, request); err != nil {
		return pin, err
	}
	result, reconcileErr := r.Workspace.ReconcileIntegration(ctx)
	var conflict *gitstate.IntegrationConflictError
	if reconcileErr != nil && !errors.As(reconcileErr, &conflict) {
		return pin, reconcileErr
	}
	if result.ID != "" && (result.State == "conflict" || result.State == "prepared" || result.State == "resolved" || result.State == "not-applied") {
		pending, e := r.Workspace.RetainedIntegration(result.ID)
		if e != nil {
			return pin, e
		}
		if pending.Evidence != value.MustDigest(pin.Pull) {
			if err = r.Workspace.SupersedeUnappliedIntegration(ctx, pending.ID); err != nil {
				return pin, err
			}
			conflict = nil
			result.State = "superseded"
		} else if integrationUnrelated(request, pending) {
			return pin, nil
		}
	}
	if conflict != nil && ctx.Value(integrationDeferRepairKey{}) == true {
		return pin, integrationBlocked(conflict.Plan, conflict)
	}
	if conflict != nil {
		if err = r.repairExternalConflict(ctx, request, conflict.Plan); err != nil {
			return pin, integrationBlocked(conflict.Plan, err)
		}
	}
	// Existing objects alone do not establish current remote refs. Fetch the
	// exact observed branches into private append-only refs, then reobserve.
	for _, source := range []struct{ repository, ref, oid string }{{pin.Pull.HeadRepository, pin.Pull.HeadRef, pin.Pull.Head}, {pin.Pull.Repository, pin.Pull.BaseRef, pin.Pull.BaseTip}} {
		repository := strings.TrimPrefix(source.repository, pin.Pull.Host+"/")
		remote := "https://" + pin.Pull.Host + "/" + repository + ".git"
		if _, err = github.RemoteIdentity(remote); err != nil {
			return pin, err
		}
		if (len(source.oid) != 40 && len(source.oid) != 64) || strings.Trim(source.oid, "0123456789abcdef") != "" {
			return pin, errors.New("invalid observed integration object identity")
		}
		if _, err = tasks.Git(ctx, r.Directory, "check-ref-format", "refs/heads/"+source.ref); err != nil {
			return pin, errors.New("invalid observed integration branch")
		}
		if source.ref == "" || strings.ContainsAny(source.ref, "\x00\n\r") {
			return pin, errors.New("invalid observed integration ref")
		}
		private := "refs/dk-workflows/integration-fetch/" + value.Hash([]byte(r.PR)) + "/" + source.oid
		// An already pinned object still needs live GitHub branch/permission reads;
		// it need not repeat a network fetch when this process already has the pin.
		existing, resolveErr := gitstate.Resolve(ctx, r.Directory, private, "commit")
		if resolveErr != nil || existing != source.oid {
			if _, err = tasks.Git(ctx, r.Directory, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", remote, "refs/heads/"+source.ref+":"+private); err != nil {
				return pin, fmt.Errorf("external integration fetch unavailable: %w", err)
			}
			actual, e := gitstate.Resolve(ctx, r.Directory, private, "commit")
			if e != nil || actual != source.oid {
				return pin, errors.Join(e, errors.New("remote branch changed during fetch; reobserve before another attempt"))
			}
		}
	}
	current, err := r.observeExternal(ctx)
	if err != nil {
		return pin, err
	}
	if err = pin.Check(current, true, true, true); err != nil {
		return pin, err
	}
	if err = github.RequireWriteAccess(ctx, r.API, current.Pull); err != nil {
		return pin, err
	}
	source := gitstate.IntegrationSource{Head: pin.Pull.Head, Target: pin.Pull.BaseTip, Evidence: value.MustDigest(pin.Pull)}
	// Keep unchanged eligible siblings reusable. No-op observations do not append
	// ownership or task history and cannot adopt unrelated foreign files.
	if result.State != "prepared" && result.State != "not-applied" && result.State != "resolved" {
		head, e := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
		if e != nil {
			return pin, e
		}
		reachable := true
		for _, external := range []string{source.Head, source.Target} {
			if _, e = tasks.Git(ctx, r.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", external, head); e != nil {
				reachable = false
			}
		}
		if reachable {
			return r.publishIntegratedRevision(ctx, boundary, request, pin, result.ID)
		}
	}
	plan, err := r.Workspace.PlanIntegration(ctx, source)
	if errors.As(err, &conflict) {
		if integrationUnrelated(request, conflict.Plan) {
			return pin, nil
		}
		if ctx.Value(integrationDeferRepairKey{}) == true {
			return pin, integrationBlocked(conflict.Plan, conflict)
		}
		if err = r.repairExternalConflict(ctx, request, conflict.Plan); err != nil {
			return pin, integrationBlocked(conflict.Plan, err)
		}
		plan, err = r.Workspace.PlanIntegration(ctx, source)
	}
	if err != nil {
		return pin, err
	}
	transitions := map[string]func(context.Context) error{}
	gate := func(call context.Context, plan gitstate.IntegrationPlan, phase string) error {
		attached, e := r.attachDevelopment(call, request)
		if e != nil {
			return e
		}
		if e = r.inspectCIRound(call, attached); e != nil {
			return e
		}
		live, e := r.observeExternal(call)
		if e != nil {
			return e
		}
		if e = pin.Check(live, true, true, true); e != nil {
			return e
		}
		if e = github.RequireWriteAccess(call, r.API, live.Pull); e != nil {
			return e
		}
		if r.Engine != nil && r.Engine.Lifecycle != nil {
			if e = r.Engine.Lifecycle.InspectPolicies(call, func(m value.Map) error {
				if m["state"] == "canceled" {
					return errors.New("whole-workflow stop prevents integration")
				}
				return nil
			}); e != nil {
				return e
			}
		}
		if r.Engine != nil && r.Engine.DevelopmentGate != nil {
			if e = r.Engine.DevelopmentGate(call, request); e != nil {
				return e
			}
		}
		if e = r.verifyIntegrationRepairs(call, request, plan); e != nil {
			return e
		}
		if phase == "observed" {
			for _, consume := range transitions {
				if e = consume(call); e != nil {
					return e
				}
			}
			return nil
		}
		// The immutable phase intent is already captured by this controller-only
		// token. Consume it only after all fresh lifecycle, permission, original
		// repair/source and development checks above; do not rederive Git blobs
		// merely to discard them when the exact existing intent is consumed.
		if consume := transitions[phase]; consume != nil {
			return consume(call)
		}
		changes := []policies.Change{}
		proposed := map[string]string{}
		phaseChanges, e := gitstate.IntegrationPhaseChanges(call, r.Directory, plan, phase)
		if e != nil {
			return e
		}
		for _, c := range phaseChanges {
			change, changed := integrationPolicyChange(c)
			if !changed {
				continue
			}
			changes = append(changes, change)
			if c.AfterHash != "" {
				bytes, err := r.Workspace.IntegrationContent(call, c.After)
				if err != nil {
					return err
				}
				proposed[c.Path] = string(bytes)
			}
		}
		candidate := request
		candidate.Inputs = value.Merge(request.Inputs, value.Map{"external_integration": value.Map{"id": plan.ID, "ours": plan.Ours, "theirs": plan.Theirs, "target": plan.Target, "base": plan.Base, "tree": plan.Tree, "repair_evidence": plan.RepairEvidence, "repair_history": plan.RepairHistory, "remote": plan.Evidence}})
		var prepareErr error
		candidate, prepareErr = r.attachDevelopment(call, candidate)
		if prepareErr != nil {
			return prepareErr
		}
		candidate = r.bindActionGate(candidate, call)
		consume, prepareErr := r.prepareIntegrationAction(call, candidate, policies.Action{Boundary: phase, Changes: changes, Evidence: value.MustDigest(candidate.Inputs["external_integration"])}, proposed, integrationWorkingEffects(plan))
		if prepareErr == nil {
			transitions[phase] = consume
		}
		if prepareErr != nil {
			return fmt.Errorf("integration %s authority: %w", phase, prepareErr)
		}
		return nil
	}
	// Every sourced phase permit must exist before the first active effect.
	var permissionErr error
	for _, phase := range []string{"apply", "stage", "commit"} {
		permissionErr = errors.Join(permissionErr, gate(ctx, plan, phase))
	}
	if permissionErr != nil {
		return pin, integrationBlocked(plan, permissionErr)
	}

	_, err = r.Workspace.ApplyIntegration(ctx, plan.ID, gate, r.integrationFault)
	if err != nil {
		return pin, err
	}
	return r.publishIntegratedRevision(ctx, boundary, request, pin, plan.ID)
}

func validateConflictResolution(report value.Map) error {
	proposal := value.Obj(report["resolution"])
	content, hasContent := proposal["content"].(string)
	deletion, hasDelete := proposal["delete"].(bool)
	mode := value.Int(proposal["mode"])
	if len(proposal) != 3 || !hasContent || !hasDelete || !value.Equal(proposal["mode"], mode) || mode < 0 || mode > 0777 {
		return errors.New("bounded exact resolution missing")
	}
	return (gitstate.IntegrationResolution{Content: content, Mode: uint32(mode), Delete: deletion}).ValidateContent()
}

func (r *Runtime) repairExternalConflict(ctx context.Context, parent Request, plan gitstate.IntegrationPlan) error {
	if err := servicepolicy.Check(ctx, r.Repository, "resolve_conflicts"); err != nil {
		return err
	}
	attached, err := r.attachDevelopment(ctx, parent)
	if err != nil {
		return err
	}
	if err = r.inspectCIRound(ctx, attached); err != nil {
		return err
	}
	if err := r.Workspace.CheckIntegrationRepairOwnership(ctx, plan.ID); err != nil {
		return err
	}
	if r.Engine == nil || r.Engine.Worker == nil {
		return &gitstate.IntegrationConflictError{Plan: plan}
	}
	if reservation, _ := ctx.Value(nativeCapacityKey{}).(*nativeReservation); reservation != nil {
		err := reservation.deferInvestigation("external-integration/"+plan.ID, func(call context.Context) error { return r.repairExternalConflict(call, parent, plan) })
		return errors.Join(err, &gitstate.IntegrationConflictError{Plan: plan}, errors.New("conflict work deferred until active editor terminates; explicit editor refresh required"))
	}

	resolutions := []gitstate.IntegrationResolution{}
	var blocked error
	for _, conflict := range plan.Conflicts {
		supplied := value.Map{"integration": plan.ID, "ours_commit": plan.Ours, "theirs_commit": plan.Theirs, "target_commit": plan.Target, "merge_base": plan.Base, "phase": plan.ConflictKind, "remote_evidence": plan.Evidence, "path": conflict.Path}
		for _, endpoint := range []struct {
			name string
			file gitstate.IntegrationFile
		}{{"base", conflict.Base}, {"ours", conflict.Ours}, {"theirs", conflict.Theirs}} {
			content, e := r.Workspace.IntegrationContent(ctx, endpoint.file)
			if e != nil {
				return e
			}
			supplied[endpoint.name] = value.Map{"blob": endpoint.file.Blob, "mode": endpoint.file.Mode, "bytes_base64": base64.StdEncoding.EncodeToString(content), "present": endpoint.file.Blob != ""}
			if utf8.Valid(content) && !strings.ContainsRune(string(content), 0) {
				value.Obj(supplied[endpoint.name])["content"] = string(content)
			}
		}
		paths := []string{conflict.Path}
		inputs := []string{"external_conflict"}
		child := Request{ID: parent.ID + "/external-integration/" + plan.ID + "/" + value.Hash([]byte(conflict.Path)), Role: "reviewer", Invocation: config.Invocation{Instructions: "Resolve only the supplied original three-way file conflict. Return complete:true and resolution:{content:string,mode:integer,delete:boolean}, rationale and evidence. For a deletion, return empty content and mode 0. For a file, return a permission mode from 1 through 511 in decimal. Preserve intended changes from both authors. Report incomplete if semantics are uncertain. You have no Git, publication or permission authority. A proposal cannot waive any supplied human gate.", Role: "reviewer", Required: true, Agent: parent.Invocation.Agent}, Inputs: value.Map{"external_conflict": supplied}, Binding: &StageBinding{Paths: &paths, Inputs: &inputs}, Validation: parent.Validation, ValidationProfile: parent.ValidationProfile, DecisionPolicies: parent.DecisionPolicies, policyRoot: parent.policyRoot, policyOrigins: append(append([]string{}, parent.policyOrigins...), parent.ID)}
		child.development = parent.development
		child.Contract = parent.Contract + "/external-conflict-v1"
		child.Validate = validateConflictResolution
		engine := *r.Engine
		originalPrepare := engine.BeforeLeaf
		selected := child
		engine.BeforeLeaf = func(call context.Context, leaf Request) (Request, error) {
			var err error
			if originalPrepare != nil {
				leaf, err = originalPrepare(call, leaf)
			}
			if leaf.ID == child.ID {
				selected = leaf
			}
			return leaf, err
		}
		out, e := engine.execute(context.WithValue(ctx, integrationRepairKey{}, true), child, []string{"external-integration-controller"})
		if e != nil || !outcomeSatisfied(out) {
			blocked = errors.Join(blocked, e, &gitstate.IntegrationConflictError{Plan: plan})
			continue
		}
		if out.NativeEvidence == nil && (out.Evidence == "" || out.NativeReceipt == nil || len(out.Original) == 0) {
			blocked = errors.Join(blocked, errors.New("conflict proposal requires original native outcome and receipt"))
			continue
		}
		if e = child.Validate(out.Report); e != nil {
			blocked = errors.Join(blocked, e)
			continue
		}
		proposal := value.Obj(out.Report["resolution"])
		reference := out.NativeEvidence
		if reference == nil {
			reference, e = tasks.NativeReceiptReference(ctx, r.Locations, child.ID, out.Evidence, out.Original, out.NativeReceipt)
			if e != nil {
				return e
			}
		}
		proof := gitstate.IntegrationRepairProof{Assignment: child.ID, Native: reference, Report: value.MustDigest(out.Report), Decisions: decisionSelectionContents(selected.Inputs["repository_decisions"]), Setup: value.MustDigest(selected.Inputs["repository_setup"]), Output: value.Hash([]byte(value.String(proposal["content"]))), Mode: uint32(value.Int(proposal["mode"])), Delete: value.Bool(proposal["delete"])}
		resolutions = append(resolutions, gitstate.IntegrationResolution{Path: conflict.Path, Content: value.String(proposal["content"]), Mode: proof.Mode, Delete: proof.Delete, Evidence: value.MustDigest(proof), Proof: proof})
	}
	if blocked != nil {
		return blocked
	}
	if err := r.Workspace.ResolveIntegrationConflicts(ctx, plan.ID, resolutions); err != nil {
		return err
	}
	if r.integrationFault != nil {
		return r.integrationFault("after-repair")
	}
	return nil
}

func (r *Runtime) verifyIntegrationRepairs(ctx context.Context, parent Request, plan gitstate.IntegrationPlan) error {
	originals, err := r.Workspace.IntegrationRepairs(plan)
	if err != nil {
		return err
	}
	for _, original := range originals {
		if err := r.verifyIntegrationRepairOriginal(ctx, parent, original); err != nil {
			return err
		}
	}
	return nil
}
func (r *Runtime) verifyIntegrationRepairOriginal(ctx context.Context, parent Request, plan gitstate.IntegrationPlan) error {
	for path, proof := range plan.RepairProofs {
		if plan.RepairEvidence[path] != value.MustDigest(proof) || proof.Assignment == "" || proof.Native == nil {
			return errors.New("integration repair lost original attributable native proof")
		}
		native, err := tasks.ValidateNativeReceipt(ctx, r.Locations, proof.Assignment, proof.Native)
		if err != nil {
			return err
		}
		report, err := DecodeReport(value.String(native["text"]))
		if err != nil {
			return err
		}
		if native["agent"] != "reviewer" || report["complete"] != true || value.MustDigest(report) != proof.Report {
			return errors.New("integration repair original report changed")
		}
		if err = tasks.ValidateChecklistReport(tasks.CompletionChecklist(), report); err != nil {
			return err
		}
		proposal := value.Obj(report["resolution"])
		if value.Hash([]byte(value.String(proposal["content"]))) != proof.Output || value.Int(proposal["mode"]) != int(proof.Mode) || value.Bool(proposal["delete"]) != proof.Delete {
			return errors.New("integration repair no longer matches native proposal")
		}
		output := plan.RepairOutputs[path]
		content, err := r.Workspace.IntegrationContent(ctx, output)
		if err != nil {
			return err
		}
		if !proof.Delete && value.Hash(content) != proof.Output || proof.Delete && output.Blob != "" || plan.RepairModes[path] != proof.Mode {
			return errors.New("integration output differs from original native proposal")
		}
		paths := []string{path}
		inputs := []string{"external_conflict"}
		child := Request{ID: proof.Assignment, Role: "reviewer", Invocation: config.Invocation{Role: "reviewer", Agent: parent.Invocation.Agent}, Inputs: value.Map{}, Binding: &StageBinding{Paths: &paths, Inputs: &inputs}, development: parent.development, DecisionPolicies: parent.DecisionPolicies}
		child, err = r.RefreshSetupContext(ctx, child)
		if err != nil {
			return err
		}
		if value.MustDigest(child.Inputs["repository_setup"]) != proof.Setup {
			return errors.New("integration repair governing setup changed; needs-refresh")
		}
		child, err = r.selectDecisionContext(ctx, child)
		if err != nil {
			return err
		}
		if decisionSelectionContents(child.Inputs["repository_decisions"]) != proof.Decisions {
			return errors.New("integration repair governing decision/knowledge changed; needs-refresh")
		}
	}
	return nil
}

func (r *Runtime) prepareIntegrationAction(ctx context.Context, request Request, action policies.Action, proposed map[string]string, observedChanges ...[]policies.Change) (func(context.Context) error, error) {
	g := request.actionGate
	if g == nil {
		return nil, errors.New("integration lacks current action authority")
	}
	if err := checkIntegrationProofs(ctx, request.integrationBroker, request.integrationUses); err != nil {
		return nil, err
	}
	for _, original := range []bool{false, true} {
		profile, resolver, candidate := request.DecisionPolicies, g.resolver, request
		if original {
			if request.development == nil {
				continue
			}
			profile, resolver = request.development.Original.SelectedPolicies, *g.originalResolver
			candidate = request.development.request(request)
		}
		selected, err := policies.ActionAssessmentPolicies(profile, resolver, policyWriteContext(candidate, nil), action)
		if err != nil {
			return nil, err
		}
		for _, policy := range selected {
			if reservation, _ := ctx.Value(nativeCapacityKey{}).(*nativeReservation); reservation != nil {
				err := reservation.deferInvestigation("integration-action/"+action.Evidence+"/"+policy, func(call context.Context) error {
					_, e := r.AssessDecisionAction(context.WithValue(call, integrationRepairKey{}, true), request, action, proposed, policy, original)
					return e
				})
				return nil, errors.Join(err, errors.New("integration action assessment deferred until active editor terminates; explicit editor refresh required"))
			}
			if _, err = r.AssessDecisionAction(context.WithValue(ctx, integrationRepairKey{}, true), request, action, proposed, policy, original); err != nil {
				return nil, err
			}
		}
	}
	return prepareActionTransition(ctx, request, action, observedChanges...)
}

func integrationWorkingEffects(plan gitstate.IntegrationPlan) []policies.Change {
	changes := []policies.Change{}
	for _, c := range plan.Changes {
		if change, changed := integrationPolicyChange(c); changed {
			changes = append(changes, change)
		}
	}
	return changes
}

// integrationPolicyChange keeps structural policy kinds and exact Git facts
// consistent at integration and publication boundaries. Callers decide whether
// unchanged deltas are retained in their action or omitted.
func integrationPolicyChange(c gitstate.IntegrationChange) (policies.Change, bool) {
	kind := "modify"
	if c.BeforeHash == "" {
		kind = "add"
	}
	if c.AfterHash == "" {
		kind = "delete"
	}
	if c.BeforeHash == c.AfterHash && c.BeforeMode != c.AfterMode {
		kind = "mode"
	}
	return policies.Change{Path: c.Path, Kind: kind, Before: c.BeforeHash, After: c.AfterHash, BeforeMode: c.BeforeMode, AfterMode: c.AfterMode}, c.BeforeHash != c.AfterHash || c.BeforeMode != c.AfterMode
}
