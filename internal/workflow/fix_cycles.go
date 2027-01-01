package workflow

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type fixDispositionsKey struct{}
type fixRefreshKey struct{}
type fixLifecycleKey struct{}
type feedbackCycleKey struct{}

func completedFixImplementation(ctx context.Context, request Request, store *tasks.Store) (bool, error) {
	if ctx.Value(fixRefreshKey{}) != true || request.Role != "implementation" || request.commitController != nil || store == nil {
		return false, nil
	}
	manifest, err := store.Read()
	if err != nil {
		return false, err
	}
	skill := request.Invocation.Skill
	if skill == "" {
		skill = semanticLeafSkill
	}
	entry := value.Obj(value.Obj(manifest["entries"])[tasks.Key(store.Subject, request.ID, skill, nil)])
	if entry["go_reviewer_phase"] == nil || entry["result"] == nil || entry["claim"] != nil || entry["invalidated"] != nil {
		return false, nil
	}
	saved, err := store.Saved(entry)
	if err != nil || saved["status"] != "complete" {
		return false, err
	}
	lifecycle, _ := ctx.Value(fixLifecycleKey{}).(*tasks.Workflow)
	if lifecycle == nil {
		return false, nil
	}
	accepted := false
	err = lifecycle.InspectPolicies(ctx, func(m value.Map) error {
		row := value.Obj(value.Obj(m["tasks"])[request.ID])
		accepted = row["state"] == "succeeded" && value.Equal(row["native_result"], entry["result"])
		return nil
	})
	return accepted, err
}

// Projections never replace native originals or historical boundary receipts.
// Only a verified disposition for that exact finding/result may hide it from
// the current dependency report. Current code coverage is a separate obligation.
func fixFindingID(out Outcome, finding any) string {
	return value.MustDigest(value.Map{"task": out.ID, "native": out.NativeEvidence, "evidence": out.Evidence, "finding": finding})
}

func projectFixDispositions(ctx context.Context, outcomes []Outcome) []Outcome {
	dispositions, _ := ctx.Value(fixDispositionsKey{}).(map[string]string)
	return projectRejectedFindings(outcomes, dispositions)
}

func projectRejectedFindings(outcomes []Outcome, dispositions map[string]string) []Outcome {
	projected := make([]Outcome, len(outcomes))
	for i, out := range outcomes {
		children, composite := out.Report["tasks"].([]Outcome)
		out.Report = value.Merge(out.Report, value.Map{})
		if composite {
			children = projectRejectedFindings(children, dispositions)
			// Finding projection must retain other controller-owned outputs,
			// including verified per-item answer references.
			for key, field := range aggregate(out.ID, children).Report {
				out.Report[key] = field
			}
		} else {
			remaining := []any{}
			proofs := []any{}
			for _, finding := range value.List(out.Report["findings"]) {
				if proof := dispositions[fixFindingID(out, finding)]; proof != "" {
					proofs = append(proofs, proof)
				} else {
					remaining = append(remaining, finding)
				}
			}
			if _, ok := out.Report["findings"].([]any); ok {
				out.Report["findings"] = remaining
			}
			if len(proofs) > 0 {
				out.Report["verified_dispositions"] = proofs
			}
		}
		projected[i] = out
	}
	return projected
}

func fixConcerns(out Outcome) bool {
	if raw := out.Report["concerns"]; raw != nil {
		rows, ok := raw.([]any)
		if !ok || len(rows) > 0 {
			return true
		}
	}
	if children, ok := out.Report["tasks"].([]Outcome); ok {
		for _, child := range children {
			if fixConcerns(child) {
				return true
			}
		}
	}
	return false
}

func fixFindings(out Outcome) []any {
	var findings []any
	if children, ok := out.Report["tasks"].([]Outcome); ok {
		for _, child := range children {
			findings = append(findings, fixFindings(child)...)
		}
		return findings
	}
	for _, finding := range value.List(out.Report["findings"]) {
		findings = append(findings, value.Map{"id": fixFindingID(out, finding), "task": out.ID, "finding": finding, "native": out.NativeEvidence, "evidence": out.Evidence})
	}
	// Only an actually executed, joined, failing controller check can become
	// a repair assignment. Admission errors, skipped tests and unknown effects
	// retain their blocking diagnostics instead of being treated as code bugs.
	if validation := executedFixValidationFailure(out); validation != nil {
		finding := value.Map{"kind": "validation_failure", "operation": validation["arguments"], "result": validation}
		findings = append(findings, value.Map{"id": fixFindingID(out, finding), "task": out.ID, "finding": finding, "execution_receipt": validation["execution_receipt"]})
	}
	return findings
}

func executedFixValidationFailure(out Outcome) value.Map {
	validation := value.Obj(out.Report["validation"])
	if out.validationFailure && !out.Complete && validation["process_started"] == true && validation["process_joined"] == true && validation["inputs_current"] == true && validation["canceled"] == false && validation["deadline_exceeded"] == false && value.Int(validation["exit_status"]) != 0 && value.Obj(validation["execution_receipt"]) != nil {
		return validation
	}
	return nil
}

func failedSelectedFixValidation(out Outcome) bool {
	if children, ok := out.Report["tasks"].([]Outcome); ok {
		for _, child := range children {
			if failedSelectedFixValidation(child) {
				return true
			}
		}
	}
	return out.validationFailure && !out.Complete
}

func currentFixReview(out Outcome) bool {
	if children, ok := out.Report["tasks"].([]Outcome); ok {
		for _, child := range children {
			if currentFixReview(child) {
				return true
			}
		}
		return false
	}
	return out.currentReview && outcomeSatisfied(out)
}

func failedFixTask(out Outcome) bool {
	if out.Optional {
		return false
	}
	if children, ok := out.Report["tasks"].([]Outcome); ok {
		for _, child := range children {
			if failedFixTask(child) {
				return true
			}
		}
		return false
	}
	return !outcomeSatisfied(out)
}

func selectedFixImplementation(out Outcome) Outcome {
	if children, ok := out.Report["tasks"].([]Outcome); ok {
		for _, child := range children {
			if found := selectedFixImplementation(child); found.ID != "" {
				return found
			}
		}
	}
	if out.currentImplementation && outcomeSatisfied(out) && len(out.NativeEvidence) > 0 {
		return out
	}
	return Outcome{}
}

func fixAwaitingPublication(out Outcome) bool {
	if out.awaitingPublication {
		return true
	}
	if children, ok := out.Report["tasks"].([]Outcome); ok {
		for _, child := range children {
			if fixAwaitingPublication(child) {
				return true
			}
		}
	}
	return false
}

func (r *Runtime) fixRevision(ctx context.Context, request Request) (string, error) {
	pin, err := r.ObserveBoundary(ctx, "semantic", request)
	if err != nil {
		return "", err
	}
	return r.fixRevisionAtPin(ctx, pin, request)
}

func (r *Runtime) fixRevisionAtPin(ctx context.Context, pin github.LifecyclePin, request Request) (string, error) {
	tree, err := sourceEffectTree(ctx, r.Directory)
	if err != nil {
		return "", err
	}
	var items any
	var catalog any
	if ctx.Value(feedbackCycleKey{}) == true {
		items, err = r.currentFeedbackItems(ctx)
		if err != nil {
			return "", err
		}
		if r.DecisionWorker != nil {
			decisions, err := r.decisions(ctx, Request{ID: request.ID + "/current-decision-context", Invocation: config.Invocation{Skill: config.RepoDecisions, Agent: request.Invocation.Agent}, Inputs: value.Map{}})
			if err != nil {
				return "", err
			}
			catalog = decisions.Report["catalog_snapshot"]
		}
	}
	return value.MustDigest(value.Map{"head": pin.Pull.Head, "base": pin.Pull.Base, "target": pin.Pull.BaseTip, "tree": tree, "feedback": items, "decision_catalog": catalog}), nil
}

// The outer controller owns automatic continuation under the original fix
// authority. Managed refresh/retry admission still charges the original Store;
// this loop cannot reset a task, a shared cycle, or an uncertain effect.
func (r *Runtime) fixPlan(ctx context.Context, request Request, round func(context.Context, Request) (Outcome, error)) (Outcome, error) {
	if r.Workspace == nil || r.Effects == nil || r.Engine.Lifecycle == nil {
		return Outcome{ID: request.ID}, errors.New("fix cycles require the original managed stores and workspace")
	}
	for _, kind := range []string{"tasks", "finalizers"} {
		groups, _, err := r.Engine.Config.Plan(request.Invocation.Skill, kind, r.Repository, r.Engine.Upstream, request.Invocation.Options)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		for _, group := range groups {
			for _, call := range group {
				switch call.Skill {
				case "dk-workflows:dk-pr-feedback-read", "dk-workflows:dk-pr-feedback-address", "dk-workflows:dk-pr-feedback-reply", "dk-workflows:dk-pr-description", "dk-workflows:dk-pr-decisions", "dk-workflows:dk-pr-publish":
					ctx = context.WithValue(ctx, feedbackCycleKey{}, true)
				}
			}
		}
	}
	dispositions := map[string]string{}
	ctx = context.WithValue(ctx, fixDispositionsKey{}, dispositions)
	// A resumed owning fix is authorized to refresh changed consumed evidence.
	// Native claims and unknown effects still require their exact recovery IDs.
	ctx = context.WithValue(ctx, fixRefreshKey{}, true)
	ctx = context.WithValue(ctx, fixLifecycleKey{}, r.Engine.Lifecycle)
	var validation Outcome
	var failedCandidate *localCandidateFailure
	for {
		request.lifecycle = nil
		if err := r.reconcileCIRepairs(ctx, request); err != nil {
			return Outcome{ID: request.ID}, err
		}
		if err := r.reconcileFixRepairs(ctx, request); err != nil && (failedCandidate != nil || !errors.As(err, &failedCandidate)) {
			return Outcome{ID: request.ID}, err
		}
		var err error
		request, err = r.RefreshStageContext(ctx, request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		before, err := r.fixRevision(ctx, request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		hasRepairs, err := r.hasFixRepairs(ctx, request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		ciMode, err := r.developmentCIRound(ctx, request)
		if err != nil {
			return Outcome{}, err
		}
		extra, err := r.selectedFeedbackOperations(ctx, request)
		if err != nil {
			return Outcome{ID: request.ID}, err
		}
		managedReadiness := request.development != nil && managesReadiness(request.development.Original)
		var out Outcome
		var runErr error
		var completed []string
		if failedCandidate == nil && hasRepairs && !ciMode {
			failedCandidate, err = r.retainedLocalCandidateFailure(ctx, request)
			if err != nil {
				return out, err
			}
		}
		if failedCandidate != nil {
			validation, runErr = failedCandidate.outcome, failedCandidate.err
			failedCandidate = nil
			out = validation
		} else if hasRepairs || (managedReadiness || len(extra) > 0) && !ciMode {
			validation, completed, runErr = r.validateFixRepair(ctx, request)
			out = validation
		}
		if runErr == nil {
			if validation.ID != "" {
				request.lifecycle = nil
				request, err = r.RefreshStageContext(ctx, request)
				if err != nil {
					return out, err
				}
			}
			out, runErr = round(context.WithValue(ctx, feedbackValidationKey{}, completed), request)
		}
		if err = ctx.Err(); err != nil {
			return out, errors.Join(runErr, err)
		}
		if fixConcerns(out) {
			out.Complete = false
			return out, errors.Join(runErr, errors.New("unresolved concerns prevent fix cycle completion"))
		}
		request.lifecycle = nil
		request, err = r.RefreshStageContext(ctx, request)
		if err != nil {
			return out, errors.Join(runErr, err)
		}
		after, err := r.fixRevision(ctx, request)
		if err != nil {
			return out, errors.Join(runErr, err)
		}
		publishCandidate := fixAwaitingPublication(out) || before != after && (managedReadiness || ciMode && len(fixFindings(out)) > 0)
		if publishCandidate && (ciMode || !failedSelectedFixValidation(out)) {
			implementation := selectedFixImplementation(out)
			if prose := verifiedProseEdit(out); prose.ID != "" {
				implementation = prose
			}
			if implementation.ID != "" && (ciMode || managedReadiness) {
				_, paths, err := r.Workspace.CommitChanges(ctx)
				if err != nil {
					return out, err
				}
				if len(paths) > 0 {
					if err = r.publishSelectedFixImplementation(ctx, request, after, implementation); err != nil && !errors.As(err, &failedCandidate) {
						return out, errors.Join(runErr, err)
					}
					clear(dispositions)
					continue
				}
			}
		}
		findings := fixFindings(out)
		if len(findings) > 0 {
			findingCtx := integrationContext(ctx, out.Integrations)
			confirmed, proofs, err := r.verifyFixFindings(findingCtx, request, after, findings)
			if err != nil {
				return out, errors.Join(runErr, err)
			}
			if len(confirmed) > 0 {
				if err = r.repairFixFindings(findingCtx, request, after, confirmed); err != nil && !errors.As(err, &failedCandidate) {
					return out, errors.Join(runErr, err)
				}
				// All dispositions must be checked against the repaired code. No
				// pre-edit dismissal grants permission to hide a new-head finding.
				clear(dispositions)
				continue
			}
			for id, proof := range proofs {
				dispositions[id] = proof
			}
			// A disposition resolves its finding, never an executed check or an
			// independent required task failure. Retain that original blocker.
			if failedFixTask(out) {
				return out, errors.Join(runErr, errors.New("required task remains incomplete after finding verification"))
			}
			continue
		}
		if runErr != nil {
			return out, runErr
		}
		if !currentFixReview(out) {
			out.Complete = false
			out.Report = value.Merge(out.Report, value.Map{"complete": false})
			return out, errors.New("required current-head code review coverage is missing; historical start/end reviews cannot establish completion")
		}
		if before != after {
			clear(dispositions)
			continue
		}
		out.reviewRevision = after
		out.reviewFeedback = ctx.Value(feedbackCycleKey{}) == true
		if validation.ID != "" {
			out.Report["cycle_validation"] = validation
		}
		return out, nil
	}
}

func verifyFixReport(report value.Map, findings []any) ([]any, error) {
	rows, ok := report["dispositions"].([]any)
	if !ok || len(rows) != len(findings) || fixConcerns(Outcome{Report: report}) || len(value.List(report["findings"])) > 0 {
		return nil, errors.New("finding verification lacks complete dispositions")
	}
	byID := map[string]any{}
	for _, raw := range findings {
		byID[value.String(value.Obj(raw)["id"])] = raw
	}
	var confirmed []any
	for _, raw := range rows {
		row := value.Obj(raw)
		id := value.String(row["id"])
		finding, exists := byID[id]
		if !exists || !value.Text(row["reason"]) || len(value.List(row["references"])) == 0 {
			return nil, errors.New("unverified or duplicate finding disposition")
		}
		for _, reference := range value.List(row["references"]) {
			if !value.Text(reference) {
				return nil, errors.New("finding verification contains an invalid source reference")
			}
		}
		delete(byID, id)
		switch row["status"] {
		case "confirmed":
			confirmed = append(confirmed, finding)
		case "resolved", "false_positive":
		default:
			return nil, errors.New("unverified finding prevents cycle completion")
		}
	}
	return confirmed, nil
}

func (r *Runtime) verifyFixFindings(ctx context.Context, request Request, revision string, findings []any) ([]any, map[string]string, error) {
	key := value.MustDigest(value.Map{"revision": revision, "findings": findings})
	id := request.ID + "/finding-verification/" + key
	child := ciChild(request, id, "reviewer", "Verify EVERY supplied finding against current source. Return dispositions [{id,status:confirmed|resolved|false_positive|unverified,reason,references:[source evidence]}], concerns, evidence and checklist. Report unverified when evidence is insufficient. Use supplied tools; do not edit, coordinate, run Git, schedule CI or publish.", value.Map{"findings": findings})
	child.Validate = func(report value.Map) error { _, err := verifyFixReport(report, findings); return err }
	out, err := r.Engine.execute(ctx, child, nil)
	if err != nil || !outcomeSatisfied(out) || len(out.NativeEvidence) == 0 {
		return nil, nil, errors.Join(err, errors.New("finding verification incomplete or lacks immutable native evidence"))
	}
	fresh, err := r.fixRevision(ctx, request)
	if err != nil || fresh != revision {
		return nil, nil, errors.Join(err, errors.New("finding verification source changed; needs-refresh"))
	}
	confirmed, err := verifyFixReport(out.Report, findings)
	proofs := map[string]string{}
	for _, raw := range value.List(out.Report["dispositions"]) {
		proofs[value.String(value.Obj(raw)["id"])] = value.MustDigest(out.NativeEvidence)
	}
	return confirmed, proofs, err
}

func (r *Runtime) fixRepairRecord(ctx context.Context, request Request, revision string, findings []any) (value.Map, error) {
	settings, err := r.Engine.Config.Effective(request.Invocation.Skill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if err != nil {
		return nil, err
	}
	limit := value.Int(value.Obj(settings.Options["limits"])["review_cycles"])
	if limit < 1 || limit > 5 {
		return nil, errors.New("invalid owning fix cycle limit")
	}
	key := value.MustDigest(value.Map{"task": request.ID, "revision": revision, "findings": findings})
	var record value.Map
	uses, _ := ctx.Value(integrationContextKey{}).([]integrationUse)
	err = request.development.Control.PolicyControl(ctx, func(m value.Map) error {
		state := value.Obj(m["go_fix_repairs"])
		if state == nil {
			if _, exists := m["go_fix_repairs"]; exists {
				return errors.New("damaged fix repair budget; preserve original control")
			}
			state = value.Map{"version": 1, "limit": limit, "rounds": value.Map{}}
			m["go_fix_repairs"] = state
		}
		rows := value.Obj(state["rounds"])
		if !value.Equal(state["version"], 1) || rows == nil || value.Int(state["limit"]) < 1 || value.Int(state["limit"]) > 5 {
			return errors.New("damaged retained fix repair budget")
		}
		if limit < value.Int(state["limit"]) {
			state["limit"] = limit
		}
		record = value.Obj(rows[key])
		if record == nil {
			if len(rows) >= value.Int(state["limit"]) {
				return errors.New("owning fix repair cycle allowance exhausted")
			}
			record = value.Map{"task": request.ID + "/fix-repair/" + key, "revision": revision, "findings": value.MustDigest(findings)}
			if len(uses) != 0 {
				record[integrationEvidenceKey] = value.Clone(uses)
			}
			rows[key] = record
		}
		if !value.Text(record["task"]) || record["revision"] != revision || record["findings"] != value.MustDigest(findings) {
			return errors.New("retained fix repair identity changed")
		}
		record = value.Clone(record).(value.Map)
		record["key"] = key
		return nil
	})
	return record, err
}

func updateFixRepair(ctx context.Context, request Request, record, fields value.Map) error {
	return request.development.Control.PolicyControl(ctx, func(m value.Map) error {
		rows := value.Obj(value.Obj(m["go_fix_repairs"])["rounds"])
		old := value.Obj(rows[value.String(record["key"])])
		if old == nil || old["task"] != record["task"] {
			return errors.New("fix repair reservation lost")
		}
		rows[value.String(record["key"])] = value.Merge(old, fields)
		return nil
	})
}

func (r *Runtime) hasFixRepairs(ctx context.Context, request Request) (bool, error) {
	found := false
	err := request.development.Control.InspectPolicies(ctx, func(m value.Map) error {
		for _, raw := range value.Obj(value.Obj(m["go_fix_repairs"])["rounds"]) {
			row := value.Obj(raw)
			if strings.HasPrefix(value.String(row["task"]), request.ID+"/fix-repair/") && row["implementation"] != nil {
				found = true
			}
		}
		return nil
	})
	return found, err
}

func (r *Runtime) repairFixFindings(ctx context.Context, request Request, revision string, findings []any) error {
	record, err := r.fixRepairRecord(ctx, request, revision, findings)
	if err != nil {
		return err
	}
	uses, err := decodeIntegrationUses(record[integrationEvidenceKey])
	if err != nil {
		return err
	}
	ctx = integrationContext(ctx, uses)
	if err = checkIntegrationProofs(ctx, r.Engine.Integrations, uses); err != nil {
		return err
	}
	id := value.String(record["task"])
	child := ciChild(request, id+"/implementation", "implementation", "Repair only the supplied independently confirmed findings using supplied source tools and selected targeted validation. Report unresolved concerns, evidence and checklist. Leave Git, PR state, CI scheduling and publication to Go.", value.Map{"confirmed_findings": findings})
	child.commitController = &request
	if native := value.Obj(record["implementation"]); native != nil {
		if _, err = tasks.ValidateNativeReceipt(ctx, r.Locations, child.ID, native); err != nil {
			return err
		}
		request.commitImplementation = native
	} else {
		if r.Engine.fixDecisions != nil {
			owner := request
			owner.ID = id
			checked, checkErr := r.Engine.fixDecisions(ctx, owner, nil)
			if checkErr != nil {
				return checkErr
			}
			ctx = context.WithValue(ctx, decisionHandoffKey{}, decisionHandoff{assignment: request.Invocation.Instructions, evidence: checked.reconciledDecisions})
		}
		out, err := r.Engine.execute(ctx, child, nil)
		if err != nil || !outcomeSatisfied(out) || fixConcerns(out) || len(value.List(out.Report["findings"])) > 0 || len(out.NativeEvidence) == 0 {
			return errors.Join(err, errors.New("focused managed finding repair incomplete"))
		}
		request.commitImplementation = out.NativeEvidence
		if err = updateFixRepair(ctx, request, record, value.Map{"implementation": out.NativeEvidence}); err != nil {
			return err
		}
		record = value.Merge(record, value.Map{"implementation": out.NativeEvidence})
	}
	return r.finishFixImplementation(ctx, request, record)
}

func (r *Runtime) publishSelectedFixImplementation(ctx context.Context, request Request, revision string, out Outcome) error {
	ctx = integrationContext(ctx, out.Integrations)
	record, err := r.fixRepairRecord(ctx, request, revision, []any{value.Map{"selected_implementation": out.ID, "native": out.NativeEvidence}})
	if err != nil {
		return err
	}
	fields := value.Map{"implementation": out.NativeEvidence, "implementation_task": out.ID, "publication_only": true}
	if out.proseEdit != nil {
		fields["prose_edit"] = out.proseEdit
	}
	if err = updateFixRepair(ctx, request, record, fields); err != nil {
		return err
	}
	return r.finishFixImplementation(ctx, request, value.Merge(record, fields))
}

func fixImplementationTask(record value.Map) string {
	if id := value.String(record["implementation_task"]); id != "" {
		return id
	}
	return value.String(record["task"]) + "/implementation"
}

func (r *Runtime) finishFixImplementation(ctx context.Context, request Request, record value.Map) error {
	uses, err := decodeIntegrationUses(record[integrationEvidenceKey])
	if err != nil {
		return err
	}
	ctx = integrationContext(ctx, uses)
	if err = checkIntegrationProofs(ctx, r.Engine.Integrations, uses); err != nil {
		return err
	}
	if _, err := tasks.ValidateNativeReceipt(ctx, r.Locations, fixImplementationTask(record), value.Obj(record["implementation"])); err != nil {
		return err
	}
	pin, err := r.ObserveBoundary(ctx, "editing", request)
	if err != nil {
		return err
	}
	request.commitImplementation = value.Obj(record["implementation"])
	request.ID = value.String(record["task"])
	localProof, err := r.validateBeforeFixPublication(ctx, request, record)
	if err != nil {
		return err
	}
	plan, err := r.PrepareDevelopmentCommits(ctx, request)
	if err != nil {
		return err
	}
	if plan.ID == "" || plan.After.Head == pin.Pull.Head && !value.Text(record["operation"]) {
		return errors.New("confirmed finding repair produced no new owned commit")
	}
	if edit := value.Obj(record["prose_edit"]); edit != nil {
		if err := r.verifyProseCommit(ctx, edit, record, pin.Pull, plan.After.Head); err != nil {
			return err
		}
	}
	if localProof != nil {
		if err = r.requireLocalFixPublication(ctx, request, plan.After.Head, localProof); err != nil {
			return err
		}
		record = value.Merge(record, value.Map{"local_validation": localProof})
	}
	if err = r.publishFixRepair(ctx, request, pin, plan, record); err != nil {
		return err
	}
	if r.integrationFault != nil {
		if err = r.integrationFault("after-fix-repair-publication"); err != nil {
			return err
		}
	}
	return updateFixRepair(ctx, request, record, value.Map{"phase": "complete"})
}

// Re-enter the original repair before admitting another revision. Its captured
// assignment supplies the findings; only compact digests and native references
// live in the existing workflow control. Unknown native/effect claims still
// follow ordinary managed recovery, never a new task identity.
func (r *Runtime) reconcileFixRepairs(ctx context.Context, request Request) error {
	var records []value.Map
	err := request.development.Control.InspectPolicies(ctx, func(m value.Map) error {
		state := value.Obj(m["go_fix_repairs"])
		if _, exists := m["go_fix_repairs"]; exists && (state == nil || !value.Equal(state["version"], 1) || value.Obj(state["rounds"]) == nil || value.Int(state["limit"]) < 1 || value.Int(state["limit"]) > 5) {
			return errors.New("damaged original fix repair state; restore without resetting")
		}
		for key, raw := range value.Obj(state["rounds"]) {
			row := value.Obj(raw)
			if row == nil || !value.Text(row["task"]) {
				return errors.New("damaged retained fix repair record")
			}
			if row["phase"] != "complete" && row["phase"] != "validation-failed" && strings.HasPrefix(value.String(row["task"]), request.ID+"/fix-repair/") {
				copy := value.Clone(row).(value.Map)
				copy["key"] = key
				records = append(records, copy)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	manifest, err := r.Effects.Read()
	if err != nil {
		return err
	}
	for _, row := range records {
		if recovered, err := r.reconcileFixPublication(ctx, request, row); err != nil {
			return err
		} else if recovered {
			continue
		}
		if row["publication_only"] == true {
			if err = r.finishFixImplementation(ctx, request, row); err != nil {
				return err
			}
			continue
		}
		id := value.String(row["task"]) + "/implementation"
		key := tasks.Key(r.Effects.Subject, id, semanticLeafSkill, nil)
		entry := value.Obj(value.Obj(manifest["entries"])[key])
		if entry == nil {
			continue // Reservation preceded native admission; no effects exist.
		}
		components := value.Obj(entry["components"])
		assignment, err := r.Effects.CapturedAssignment(tasks.Capture{Key: key, Subject: r.Effects.Subject, Components: components, Fingerprint: value.MustDigest(components)})
		if err != nil {
			return err
		}
		findings := value.List(value.Obj(value.Obj(assignment["request"])["inputs"])["confirmed_findings"])
		if len(findings) == 0 || value.MustDigest(findings) != row["findings"] {
			return errors.New("original finding repair assignment is unavailable")
		}
		if err = r.repairFixFindings(ctx, request, value.String(row["revision"]), findings); err != nil {
			return err
		}
	}
	return nil
}

// A journal proof, rather than renewed commit preparation at a historical head,
// decides whether an already dispatched repair applied. A proven unsent/rejected
// push may instead reach the remote through the existing integration controller.
// The old operation is retained and never resent after integration.
func (r *Runtime) reconcileFixPublication(ctx context.Context, request Request, record value.Map) (bool, error) {
	path := value.String(record["operation"])
	if path == "" {
		return false, nil
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return false, err
	}
	operation, err := journal.Load(path)
	if err != nil {
		return false, err
	}
	intent := value.Obj(operation["request"])
	approved := value.Obj(intent["approved"])
	if intent["kind"] != "fix-repair-push" || intent["target"] != r.PR || approved["task"] != record["task"] || value.Obj(record["implementation"]) == nil {
		return false, errors.New("original fix publication attribution changed")
	}
	if _, err = tasks.ValidateNativeReceipt(ctx, r.Locations, fixImplementationTask(record), value.Obj(record["implementation"])); err != nil {
		return false, err
	}
	plan, state, err := r.Workspace.RetainedCommits(value.String(approved["plan"]))
	if err != nil || state != "applied" || plan.After.Head != approved["commit"] || !value.Equal(plan.Implementation, record["implementation"]) {
		return false, errors.Join(err, errors.New("original fix publication lost prepared commit evidence"))
	}
	if err = r.verifyCommitAssessment(ctx, plan); err != nil {
		return false, err
	}
	if err = gitstate.VerifyPreparedCommit(ctx, r.Directory, plan); err != nil {
		return false, err
	}
	if unsentRepair(operation) {
		pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
		if err != nil {
			return false, err
		}
		head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
		if err != nil {
			return false, err
		}
		if head == plan.After.Head && value.Equal(integrationExpected(pin), intent["expected"]) {
			return false, nil // Resume the exact unsent repair through publishRepair.
		}
	}
	if operation["status"] == "pending" || operation["status"] == "verified" {
		if _, err = journal.Execute(ctx, path, &ciRepairPublisher{r, request}, true); err != nil {
			return false, err
		}
		operation, err = journal.Load(path)
		if err != nil {
			return false, err
		}
	}
	if operation["status"] == "verified" {
		return true, r.completeRecoveredFix(ctx, request, record, value.Map{"operation": path, "receipt": value.MustDigest(operation["receipt"])})
	}
	if operation["status"] != "not_applied" && operation["status"] != "prepared" {
		return false, errors.New("original fix publication remains uncertain")
	}
	// Preparation is durable before the pending intent. Load validates that a
	// prepared record has no intent; native rejection requires its sealed proof.
	pin, err := r.ObserveBoundary(ctx, "ci", request)
	if err != nil {
		return false, err
	}
	if _, err = tasks.Git(ctx, r.Directory, "--no-replace-objects", "merge-base", "--is-ancestor", plan.After.Head, pin.Pull.Head); err != nil {
		return false, errors.New("integrated remote does not contain the original finding repair")
	}
	return true, r.completeRecoveredFix(ctx, request, record, value.Map{"operation": path, "disposition": operation["status"], "integrated_head": pin.Pull.Head})
}

func (r *Runtime) completeRecoveredFix(ctx context.Context, request Request, record, proof value.Map) error {
	return request.development.Control.PolicyControl(ctx, func(m value.Map) error {
		for _, raw := range value.Obj(value.Obj(m["go_fix_repairs"])["rounds"]) {
			row := value.Obj(raw)
			if row["task"] == record["task"] && row["operation"] == proof["operation"] && value.Equal(row["implementation"], record["implementation"]) {
				row["phase"], row["publication_recovery"] = "complete", proof
				return nil
			}
		}
		return errors.New("original fix publication reservation changed during recovery")
	})
}

func (r *Runtime) publishFixRepair(ctx context.Context, request Request, pin github.LifecyclePin, plan gitstate.CommitPlan, record value.Map) error {
	return r.publishRepair(ctx, request, pin, plan, record, "fix-repair-push", updateFixRepair)
}

func (r *Runtime) validateFixRepair(ctx context.Context, request Request) (Outcome, []string, error) {
	ciMode, err := r.developmentCIRound(ctx, request)
	if err != nil {
		return Outcome{}, nil, err
	}
	child := ciChild(request, request.ID+"/cycle-validation", "validation-controller", "", nil)
	if ciMode {
		child.Invocation.Skill = "dk-workflows:dk-ci"
		out, err := r.Engine.execute(ctx, child, nil)
		return out, nil, err
	}
	calls, err := r.localFixValidationRequests(ctx, request)
	if err != nil {
		return Outcome{}, nil, err
	}
	var all []Outcome
	var completed []string
	for _, call := range calls {
		out, err := r.Engine.execute(ctx, call, nil)
		all = append(all, out)
		if err != nil || !outcomeSatisfied(out) {
			return aggregate(child.ID, all), nil, errors.Join(err, errors.New("local repair validation remains incomplete"))
		}
		completed = append(completed, value.String(call.Inputs["operation"]))
	}
	return aggregate(child.ID, all), completed, nil
}

func (r *Runtime) localFixValidationRequests(ctx context.Context, request Request) ([]Request, error) {
	if request.ValidationProfile == nil {
		return nil, errors.New("local repair validation requires the accepted validation profile")
	}
	child := ciChild(request, request.ID+"/cycle-validation", "validation-controller", "", nil)
	operations := []string{}
	for _, test := range request.ValidationProfile.TargetedTests {
		operations = append(operations, GoTestOperationID(test))
	}
	if len(operations) == 0 {
		var err error
		operations, err = defaultSuites(ctx, r.Directory)
		if err != nil {
			return nil, err
		}
	}
	selected, err := r.selectedLocalFixOperation(request)
	if err != nil {
		return nil, err
	}
	if selected != "" && !slices.Contains(operations, selected) {
		operations = append(operations, selected)
	}
	extra, err := r.selectedFeedbackOperations(ctx, request)
	if err != nil {
		return nil, err
	}
	for _, id := range extra {
		if !slices.Contains(operations, id) {
			operations = append(operations, id)
		}
	}
	calls := make([]Request, 0, len(operations))
	for _, operation := range operations {
		call := child
		call.ID += "/" + value.Hash([]byte(operation))
		call.Invocation.Skill = config.ValidationSkill
		call.Inputs = value.Map{"operation": operation}
		calls = append(calls, call)
	}
	return calls, nil
}

// A plan's explicit validation controller selects one original input. Keep that
// recipe alongside the profile's named tests, respecting each stage's binding.
func (r *Runtime) selectedLocalFixOperation(request Request) (string, error) {
	if request.Invocation.Skill == "dk-workflows:dk-pr-iter" {
		settings, err := r.Engine.Config.Effective(request.Invocation.Skill, r.Repository, r.Engine.Upstream, request.Invocation.Options)
		if err != nil {
			return "", err
		}
		request.Invocation, err = config.ParseInvocation(value.Obj(settings.Options["routes"])["own_pr"])
		if err != nil {
			return "", err
		}
		request.ID += "/own_pr"
	}
	if request.Invocation.Skill != "dk-workflows:dk-pr-fix" {
		return "", nil
	}
	request.ID, _, _ = strings.Cut(request.ID, "/fix-repair/")
	prefix, tasks, err := r.Engine.planGroups(request)
	if err != nil {
		return "", err
	}
	finals, _, err := r.Engine.Config.Plan(request.Invocation.Skill, "finalizers", r.Repository, r.Engine.Upstream, request.Invocation.Options)
	if err != nil {
		return "", err
	}
	var selected string
	for _, plan := range []struct {
		id     string
		groups [][]config.Invocation
	}{{request.ID, append(prefix, tasks...)}, {request.ID + "/finalizers", finals}} {
		index := 0
		for _, group := range plan.groups {
			for _, stage := range group {
				id := plan.id + "/" + strconv.Itoa(index)
				index++
				if stage.Skill != config.ValidationSkill {
					continue
				}
				candidate := request
				candidate.ID = id
				bound, err := bindStageInputs(candidate)
				if err != nil {
					return "", err
				}
				operation := value.String(bound.Inputs["operation"])
				if operation == "" && stage.Required {
					return "", errors.New("required local validation stage has no configured operation")
				}
				if operation != "" {
					selected = operation
				}
			}
		}
	}
	return selected, nil
}

type localCandidateFailure struct {
	outcome Outcome
	err     error
}

func (e *localCandidateFailure) Error() string { return e.err.Error() }
func (e *localCandidateFailure) Unwrap() error { return e.err }

// Keep generated validation and verification assignments out of coverage. Only
// an ordinary selected reviewer can establish current-head code review.
func selectedFixReviewer(request Request) bool {
	return request.Role == "reviewer" && request.ReviewerPhase == "" && !strings.Contains(request.ID, "/finding-verification/") && !strings.Contains(request.ID, "/ci-repair/") && !strings.Contains(request.ID, "/feedback-item/") && !strings.Contains(request.ID, "/finalizer-verification")
}
