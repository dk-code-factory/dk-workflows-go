package workflow

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func ciRepairKey(pr string, round value.Map) string {
	return value.MustDigest(value.Map{"pr": pr, "head": round["head"], "workflows": round["workflows"]})
}

// A publishing round may already be historical or awaiting reconciliation.
// Resume it as local work only while its original push is still unsent.
func (r *Runtime) preparedCIRepair(row value.Map) (value.Map, error) {
	if row["phase"] != "publishing" {
		return nil, nil
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return nil, err
	}
	op, err := journal.Load(value.String(row["operation"]))
	if err != nil || !unsentRepair(op) {
		return nil, err
	}
	req := value.Obj(op["request"])
	if req["kind"] != "ci-repair-push" || req["target"] != r.PR ||
		value.Obj(req["approved"])["task"] != row["task"] || value.Obj(req["expected"])["head"] != row["head"] {
		return nil, ci.ErrImplementationRound
	}
	return req, nil
}

func (r *Runtime) resumableCIRepair(row value.Map) (bool, error) {
	if row["phase"] == "implemented" {
		return row["operation"] == nil, nil
	}
	req, err := r.preparedCIRepair(row)
	return req != nil, err
}

func (r *Runtime) preparedCIRepairMatches(ctx context.Context, request Request, pin github.LifecyclePin, head string) (bool, error) {
	var matched bool
	err := request.development.Control.InspectPolicies(ctx, func(m value.Map) error {
		for key, raw := range value.Obj(value.Obj(m["go_ci_repairs"])["rounds"]) {
			row := value.Obj(raw)
			if row["head"] != pin.Pull.Head || request.resumeCIRepair != "" && request.resumeCIRepair != key {
				continue
			}
			req, err := r.preparedCIRepair(row)
			if err != nil {
				return err
			}
			if req != nil && value.Equal(req["expected"], integrationExpected(pin)) &&
				value.Obj(req["approved"])["commit"] == head && row["task"] == request.development.ID+"/ci-repair/"+key {
				matched = true
			}
		}
		return nil
	})
	return matched, err
}

// An unpublished workspace can enter only the selected CI controller that
// owns the completed repair. Pin its one retained round before polling CI.
func (r *Runtime) unpublishedCIRepair(ctx context.Context, request Request) (string, error) {
	selected, err := r.developmentCIRound(ctx, request)
	if err != nil || !selected {
		return "", errors.Join(err, ci.ErrImplementationRound)
	}
	var eligible string
	err = request.development.Control.InspectPolicies(ctx, func(m value.Map) error {
		for key, raw := range value.Obj(value.Obj(m["go_ci_repairs"])["rounds"]) {
			row := value.Obj(raw)
			resumable, err := r.resumableCIRepair(row)
			if err != nil {
				return err
			}
			if !resumable {
				continue
			}
			if eligible != "" || row["task"] != request.development.ID+"/ci-repair/"+key ||
				key != ciRepairKey(r.PR, row) || value.Obj(row["implementation"]) == nil {
				return ci.ErrImplementationRound
			}
			eligible = key
		}
		if eligible == "" {
			return ci.ErrImplementationRound
		}
		return nil
	})
	return eligible, err
}

func (r *Runtime) ciRepairOwner(ctx context.Context) (suggestionPolicy, bool) {
	owner, ok := ctx.Value(suggestionPolicyKey{}).(suggestionPolicy)
	return owner, ok && owner.Owner == "dk-workflows:dk-pr-fix" && r.Workspace != nil && r.Effects != nil
}

// Only a development CI observer within an owning fix workflow can repair.
// The three-round ceiling is retained on the original request across PR heads,
// observers and sessions. Native task retries keep their existing allowances.
func (r *Runtime) ciRepairRecord(ctx context.Context, request Request, snapshot value.Map) (value.Map, error) {
	a := request.development
	owner, ok := r.ciRepairOwner(ctx)
	if a == nil || !ok {
		return nil, errors.New("CI repair requires managed development and its owning fix policy")
	}
	settings, err := r.Engine.Config.Effective(owner.Owner, r.Repository, r.Engine.Upstream, owner.Options)
	if err != nil {
		return nil, err
	}
	limit := value.Int(value.Obj(settings.Options["limits"])["review_cycles"])
	if limit > 3 {
		limit = 3
	}
	if limit < 1 {
		return nil, errors.New("CI repair budget exhausted")
	}
	key := ciRepairKey(r.PR, snapshot)
	if request.resumeCIRepair != "" && key != request.resumeCIRepair {
		return nil, ci.ErrImplementationRound
	}
	task := a.ID + "/ci-repair/" + key
	var record value.Map
	err = a.Control.PolicyControl(ctx, func(m value.Map) error {
		state := value.Obj(m["go_ci_repairs"])
		if state == nil {
			if request.resumeCIRepair != "" {
				return ci.ErrImplementationRound
			}
			if _, present := m["go_ci_repairs"]; present {
				return errors.New("damaged CI repair budget")
			}
			state = value.Map{"version": 1, "limit": limit, "rounds": value.Map{}}
			m["go_ci_repairs"] = state
		}
		rows := value.Obj(state["rounds"])
		if !value.Equal(state["version"], 1) || rows == nil || value.Int(state["limit"]) < 1 || value.Int(state["limit"]) > 3 {
			return errors.New("damaged retained CI repair budget; restore without resetting")
		}
		if limit < value.Int(state["limit"]) {
			state["limit"] = limit
		}
		for _, field := range []string{"ci_reruns_per_head", "ci_repairs_per_cycle"} {
			ceiling := value.Int(value.Obj(settings.Options["limits"])[field])
			if old, present := state[field]; present {
				if !value.Equal(old, value.Int(old)) || value.Int(old) < 0 {
					return errors.New("damaged CI action budget")
				}
				ceiling = min(ceiling, value.Int(old))
			}
			state[field] = ceiling
		}
		record = value.Obj(rows[key])
		if request.resumeCIRepair != "" {
			resumable, err := r.resumableCIRepair(record)
			if err != nil || !resumable || record["task"] != task || value.Obj(record["implementation"]) == nil {
				return errors.Join(err, ci.ErrImplementationRound)
			}
		}
		if record == nil {
			if len(rows) >= value.Int(state["limit"]) {
				return errors.New("CI repair/rerun budget exhausted; private original request retains consumed rounds")
			}
			record = value.Map{"task": task, "head": snapshot["head"], "workflows": snapshot["workflows"], "phase": "reserved"}
			if contract := r.newCIDiagnosisContract(ciChild(request, value.String(record["task"])+"/diagnosis", "reviewer", "", nil)); contract != "" {
				record["diagnosis_output"] = contract
				record["diagnosis_guidance"] = ciDiagnosisCurrentBlockersVersion
			}
			implementation := ciChild(request, task+"/implementation", "implementation", "", nil)
			switch r.ciRepairProvider(implementation) {
			case agents.Claude:
				record["implementation_output"] = tasks.StructuredCIRepairImplementationVersion
				record["commit_assessment_output"] = tasks.StructuredCIRepairCommitAssessmentVersion
				record["commit_assessment_guidance"] = ciRepairCommitPostFailureVersion
			case agents.Codex:
				record["implementation_guidance"] = ciRepairRawImplementationVersion
			}
			rows[key] = record
		}
		if !value.Text(record["task"]) || record["head"] != snapshot["head"] || !value.Equal(record["workflows"], snapshot["workflows"]) {
			return errors.New("damaged CI repair identity")
		}
		diagnosisContract, pinned := record["diagnosis_output"]
		if pinned && diagnosisContract != tasks.StructuredCIRepairDiagnosisVersion && diagnosisContract != ciDiagnosisRawVersion {
			return errors.New("unsupported retained CI diagnosis output contract")
		}
		if guidance, present := record["diagnosis_guidance"]; present && (guidance != ciDiagnosisCurrentBlockersVersion || !pinned) {
			return errors.New("unsupported retained CI diagnosis guidance")
		}
		if contract, present := record["implementation_output"]; present && contract != tasks.StructuredCIRepairImplementationVersion {
			return errors.New("unsupported retained CI implementation output contract")
		}
		if guidance, present := record["implementation_guidance"]; present &&
			(guidance != ciRepairRawImplementationVersion || record["implementation_output"] != nil) {
			return errors.New("unsupported retained CI repair implementation guidance")
		}
		if contract, present := record["commit_assessment_output"]; present &&
			(contract != tasks.StructuredCIRepairCommitAssessmentVersion || record["implementation_output"] != tasks.StructuredCIRepairImplementationVersion) {
			return errors.New("unsupported retained CI repair commit assessment output contract")
		}
		if guidance, present := record["commit_assessment_guidance"]; present &&
			(guidance != ciRepairCommitPostFailureVersion || record["commit_assessment_output"] != tasks.StructuredCIRepairCommitAssessmentVersion) {
			return errors.New("unsupported retained CI repair commit assessment guidance")
		}
		record = value.Clone(record).(value.Map)
		record["key"] = key
		return nil
	})
	return record, err
}

// Reserve once per failed observation, including across process restarts.
// One managed repair loop shares its cycle across published heads.
func reserveCIAction(ctx context.Context, request Request, record value.Map, action string) error {
	return request.development.Control.PolicyControl(ctx, func(m value.Map) error {
		return claimCIAction(value.Obj(m["go_ci_repairs"]), record, action)
	})
}

func claimCIAction(state, record value.Map, action string) error {
	rows := value.Obj(state["rounds"])
	row := value.Obj(rows[value.String(record["key"])])
	if row == nil || !value.Text(row["task"]) || row["task"] != record["task"] || row["head"] != record["head"] {
		return errors.New("CI action reservation lost")
	}
	field := "ci_repairs_per_cycle"
	if action == "rerun" {
		field = "ci_reruns_per_head"
	} else if action != "repair" {
		return errors.New("invalid CI action")
	}
	used := 0
	for key, raw := range rows {
		prior := value.Obj(raw)
		kind := prior["action"]
		if kind == nil { // Pre-policy rounds retain their original charges.
			switch prior["phase"] {
			case "rerunning":
				kind = "rerun"
			case "reserved":
				continue
			default:
				kind = "repair"
			}
		}
		if kind != "repair" && kind != "rerun" {
			return errors.New("damaged CI action reservation")
		}
		if key == record["key"] {
			if kind != action {
				return errors.New("CI action changed for retained attempt")
			}
			continue
		}
		if kind == action && (action == "repair" || prior["head"] == row["head"]) {
			used++
		}
	}
	if used >= value.Int(state[field]) {
		return fmt.Errorf("CI budget exhausted for %s", field)
	}
	row["action"] = action
	return nil
}

func updateCIRepair(ctx context.Context, request Request, record, fields value.Map) error {
	return request.development.Control.PolicyControl(ctx, func(m value.Map) error {
		rows := value.Obj(value.Obj(m["go_ci_repairs"])["rounds"])
		old := value.Obj(rows[value.String(record["key"])])
		if old == nil || old["task"] != record["task"] {
			return errors.New("CI repair reservation lost")
		}
		rows[value.String(record["key"])] = value.Merge(old, fields)
		return nil
	})
}
func ciChild(parent Request, id, role, instructions string, inputs value.Map) Request {
	return Request{ID: id, Role: role, Invocation: config.Invocation{Instructions: instructions, Agent: parent.Invocation.Agent, Required: true}, Inputs: inputs, Validation: parent.Validation, ValidationProfile: parent.ValidationProfile, DecisionPolicies: parent.DecisionPolicies, Checklist: tasks.CompletionChecklist(), policyRoot: parent.policyRoot, policyOrigins: appendPolicyOrigins(parent.policyOrigins, parent.ID, id)}
}
func (r *Runtime) diagnosisEvidence(ctx context.Context, pull github.Pull, snapshot value.Map, tails bool) (value.Map, error) {
	capture := github.FailureEvidence
	if tails {
		capture = github.FailureEvidenceWithLogTails
	}
	evidence, err := capture(ctx, r.API, pull, snapshot)
	if err != nil {
		return nil, err
	}
	changes, err := gitstate.ReviewChanges(ctx, r.Directory, pull.Base, pull.Head)
	if err != nil || len(value.String(changes["diff"])) > 128<<10 {
		// Missing or large diffs can still be inspected locally for source repairs.
		evidence["changes_unavailable"] = true
	} else {
		evidence["changes"] = changes
	}
	return evidence, nil
}

func diagnosisKinds(report, evidence value.Map) (bool, error) {
	rows, ok := report["diagnoses"].([]any)
	if !ok || len(rows) == 0 || len(rows) != len(value.List(evidence["failures"])) || fixConcerns(Outcome{Report: report}) {
		return false, errors.New("CI diagnosis lacks complete named failure coverage")
	}
	seen := map[string]bool{}
	rerun := true
	for _, raw := range rows {
		d := value.Obj(raw)
		name := value.String(d["name"])
		matched := ""
		var check value.Map
		if !value.Text(name) {
			return false, errors.New("CI diagnosis lacks a check name")
		}
		for _, item := range value.List(d["named_failures"]) {
			if !value.Text(item) {
				return false, errors.New("CI diagnosis requires named failures")
			}
		}
		for _, f := range value.List(evidence["failures"]) {
			failure := value.Obj(f)
			if failure["name"] == name {
				for _, ref := range value.List(d["references"]) {
					if value.Text(ref) && ref == failure["log_ref"] {
						check = value.Obj(failure["check"])
						identity := value.String(failure["log_ref"])
						if matched != "" && matched != identity {
							return false, errors.New("CI diagnosis ambiguously covers multiple jobs")
						}
						matched = identity
					}
				}
			}
		}
		if matched == "" || seen[matched] || !value.Text(d["reason"]) || len(value.List(d["named_failures"])) == 0 {
			return false, errors.New("CI diagnosis has unsupported failure or log reference")
		}
		for _, ref := range value.List(d["references"]) {
			if ref == matched {
				continue
			}
			valid := false
			for _, raw := range value.List(evidence["artifacts"]) {
				a := value.Obj(raw)
				if value.Text(ref) && a["ref"] == ref && a["expired"] == false && value.Int(check["run_id"]) > 0 && value.Equal(a["run_id"], check["run_id"]) && value.Equal(a["attempt"], check["attempt"]) && a["head"] == evidence["head"] {
					valid = true
				}
			}
			if !valid {
				return false, errors.New("CI diagnosis has unsupported failure or log reference")
			}
		}
		seen[matched] = true
		switch d["kind"] {
		case "code", "format":
			rerun = false
		case "rerun":
		default:
			return false, errors.New("unknown CI failure remains incomplete; inspect private diagnosis")
		}
	}
	// Mixed transient/code failures are all addressed in the focused repair; no
	// check is waived and a rerun classification can only request another attempt.
	return rerun, nil
}

// A remote formatter emits a ZIP containing one format-patch.json, never a
// command to execute. Exact replacements bind head, source Git tree and hashes.
type remoteFormatPatch struct {
	Version int          `json:"version"`
	Head    string       `json:"head"`
	Tree    string       `json:"tree"`
	Effects []fileEffect `json:"effects"`
}

func (r *Runtime) remoteFormatting(ctx context.Context, evidence value.Map) (*remoteFormatPatch, error) {
	var selected value.Map
	for _, raw := range value.List(evidence["artifacts"]) {
		a := value.Obj(raw)
		if a["name"] == "dk-format-patch" {
			if selected != nil {
				return nil, errors.New("ambiguous remote formatting artifact")
			}
			selected = a
		}
	}
	if selected == nil {
		return nil, nil
	}
	if selected["expired"] != false || value.Int(selected["size"]) > 1<<20 {
		return nil, errors.New("remote formatting artifact unavailable or oversized")
	}
	resource, ok := r.API.(github.CIResourceAPI)
	if !ok {
		return nil, errors.New("remote formatting download unavailable")
	}
	raw, truncated, err := resource.CIResource(ctx, value.String(selected["ref"]), 1<<20)
	if err != nil || truncated {
		return nil, errors.Join(err, errors.New("remote formatting archive exceeds bound or unavailable"))
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	if len(archive.File) != 1 || archive.File[0].Name != "format-patch.json" || archive.File[0].UncompressedSize64 > 1<<20 {
		return nil, errors.New("remote formatting archive requires one bounded format-patch.json")
	}
	stream, err := archive.File[0].Open()
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return nil, errors.New("remote formatting patch exceeds bound")
	}
	var patch remoteFormatPatch
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&patch); err != nil {
		return nil, err
	}
	if decoder.Decode(new(any)) != io.EOF || patch.Version != 1 || patch.Head != evidence["head"] || len(patch.Effects) == 0 || len(patch.Effects) > 64 {
		return nil, errors.New("remote formatting source contract invalid")
	}
	head, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if err != nil || head != patch.Head {
		return nil, errors.New("remote formatting source head changed")
	}
	tree, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "tree")
	if err != nil || tree != patch.Tree {
		return nil, errors.New("remote formatting source tree changed")
	}
	seen := map[string]bool{}
	for _, effect := range patch.Effects {
		if effect.Kind != "modify" || effect.PreviousPath != "" || effect.Mode != effect.ExpectedMode || (effect.Mode != 0644 && effect.Mode != 0755) || effect.Path == "" || filepath.IsAbs(effect.Path) || filepath.ToSlash(filepath.Clean(effect.Path)) != effect.Path || strings.HasPrefix(effect.Path, "../") || strings.Contains(effect.Path, ":") || seen[effect.Path] {
			return nil, errors.New("remote formatter may only replace unique existing regular files")
		}
		seen[effect.Path] = true
		if _, err = editChanges(effect); err != nil {
			return nil, err
		}
		source, err := tasks.Git(ctx, r.Directory, "--no-replace-objects", "show", patch.Head+":"+effect.Path)
		if err != nil || value.Hash(source) != effect.Expected {
			return nil, errors.New("remote formatting original blob mismatch")
		}
		// Verify Git's source mode too; a symlink can never be a formatter target.
		entry, err := tasks.Git(ctx, r.Directory, "--no-replace-objects", "ls-tree", patch.Head, "--", effect.Path)
		mode := "100644 blob "
		if effect.ExpectedMode == 0755 {
			mode = "100755 blob "
		}
		if err != nil || !strings.HasPrefix(string(entry), mode) {
			return nil, errors.New("remote formatting original mode mismatch")
		}
	}
	return &patch, nil
}

func (r *Runtime) repairCIFailure(ctx context.Context, request Request, pin github.LifecyclePin, snapshot value.Map) (err error) {
	if err := servicepolicy.Check(ctx, r.Repository, "repair_ci"); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("CI repair incomplete (private workflow %s): %w", request.development.ID, err)
		}
	}()
	record, err := r.ciRepairRecord(ctx, request, snapshot)
	if err != nil {
		return err
	}
	if proof := value.String(snapshot["flake_rerun_proof"]); proof != "" && request.resumeCIRepair == "" {
		// The controller verified every failed named test. A rerun is still
		// separately gated and consumes the original round allowance.
		return r.rerunCI(ctx, request, pin, snapshot, record)
	}
	task := value.String(record["task"])
	child := ciChild(request, task+"/implementation", "implementation", "Repair only the supplied named CI failures using the relevant logs and artifact references. Apply the supplied verified remote formatting replacements exactly through apply_file_effect; never run formatters locally. Use selected targeted tests when needed. Do not run Git or publish; Go owns commit preparation, push and validation. Return concerns, evidence and required checklist.", nil)
	child.ciFailureRound = snapshot
	request.ciFailureRound = snapshot
	child.commitController = &request
	if native := value.Obj(record["implementation"]); native != nil {
		if native["output_contract"] != record["implementation_output"] {
			return errors.New("retained CI repair receipt does not match the reserved implementation output contract")
		}
		if _, err = tasks.ValidateNativeReceipt(ctx, r.Locations, child.ID, native); err != nil {
			return err
		}
		if request.resumeCIRepair != "" {
			owner := request
			owner.ID = child.ID
			if err = r.checkCIRound(ctx, owner, (*ci.Observation).CheckImplementationOwner); err != nil {
				return err
			}
		}
		request.commitImplementation = native
	} else {
		diagnosisContract := value.String(record["diagnosis_output"])
		evidence, e := ci.Classify(ctx, time.Minute, nil, func(call context.Context) (value.Map, error) {
			return r.evidenceReader().diagnosisEvidence(call, pin.Pull, snapshot, diagnosisContract != "")
		})
		if e != nil {
			return e
		}
		if err = r.CheckBoundary(ctx, "ci", pin, request); err != nil {
			return err
		}
		// A rerun becoming pending while logs were read invalidates this assignment.
		if err = r.inspectCIRound(ctx, request); err != nil {
			return err
		}
		diagnose := ciChild(request, task+"/diagnosis", "reviewer", "Classify EVERY supplied failed check as code, format, rerun (explain concrete transient infrastructure evidence and why it is unrelated to the supplied PR changes, never rerun if changes_unavailable), or unknown. Return diagnoses [{name,kind,reason,named_failures:[exact test/step/failure names],references:[supplied log_ref/artifact ref]}], concerns, evidence and checklist. Missing/truncated decisive evidence and unknown failures remain incomplete. A flake claim never waives a check. Do not edit or coordinate.", value.Map{"ci_failure_evidence": evidence})
		if diagnosisContract != "" {
			diagnose, e = r.bindCIDiagnosis(ctx, diagnose, request, evidence, diagnosisContract, record["diagnosis_guidance"] == ciDiagnosisCurrentBlockersVersion)
			if e != nil {
				return e
			}
		}
		diagnose.Validate = func(report value.Map) error { _, e := diagnosisKinds(report, evidence); return e }
		diagnosis, e := r.Engine.execute(ctx, diagnose, nil)
		if e != nil || !outcomeSatisfied(diagnosis) {
			return errors.Join(e, errors.New("CI diagnosis unfinished"))
		}
		rerun, e := diagnosisKinds(diagnosis.Report, evidence)
		if e != nil {
			return e
		}
		if err = r.CheckBoundary(ctx, "ci", pin, request); err != nil {
			return err
		}
		if diagnosisContract != "" {
			if err = r.inspectCIRound(ctx, request); err != nil {
				return err
			}
		}
		if rerun {
			if value.Obj(snapshot["flake_checks"]) != nil || snapshot["flake_evidence_blocker"] != nil {
				return errors.New("unverified named-test failures cannot use an infrastructure rerun")
			}
			if evidence["changes"] == nil {
				return errors.New("infrastructure rerun requires complete PR changes")
			}
			record["infrastructure"] = value.Map{"capture": value.MustDigest(evidence), "tails": diagnosisContract != "", "diagnosis": value.MustDigest(diagnosis.Report)}
			return r.rerunCI(ctx, request, pin, snapshot, record)
		}
		if err = reserveCIAction(ctx, request, record, "repair"); err != nil {
			return err
		}
		var patch *remoteFormatPatch
		for _, raw := range value.List(diagnosis.Report["diagnoses"]) {
			if value.Obj(raw)["kind"] == "format" {
				patch, e = ci.Classify(ctx, time.Minute, nil, func(call context.Context) (*remoteFormatPatch, error) {
					return r.evidenceReader().remoteFormatting(call, evidence)
				})
				if e != nil {
					return e
				}
				if patch == nil {
					return errors.New("format failure requires a verified remote dk-format-patch artifact")
				}
				break
			}
		}
		child.Inputs = value.Map{"ci_failure_evidence": evidence, "diagnosis": diagnosis.Report, "remote_format_patch": patch}
		child.structuredCIRepairImplementation = record["implementation_output"] == tasks.StructuredCIRepairImplementationVersion
		child.rawCIRepairImplementation = record["implementation_guidance"] == ciRepairRawImplementationVersion
		if child.structuredCIRepairImplementation || child.rawCIRepairImplementation {
			child = child.withControllerEvidence(ciDiagnosisEvidence, evidence).withControllerEvidence("diagnosis", diagnosis.Report)
			child.Validate = validateCompletedCIRepairReport
			if child.rawCIRepairImplementation {
				child.Invocation.Instructions += ciRepairRawImplementationGuide
			} else {
				child.Invocation.Instructions += ciRepairImplementationGuide
			}
		}
		if patch != nil {
			paths := []string{}
			for _, effect := range patch.Effects {
				paths = append(paths, effect.Path)
			}
			// Only pure-format assignments have a known complete source scope.
			pure, code := true, false
			for _, d := range value.List(diagnosis.Report["diagnoses"]) {
				pure = pure && value.Obj(d)["kind"] == "format"
				code = code || value.Obj(d)["kind"] == "code"
			}
			if code {
				child.Invocation.Instructions += " For overlapping code repairs, first apply the exact formatter replacement, then use a separate modify effect on its output."
			}
			if pure {
				child.Binding = &StageBinding{Paths: &paths}
			}
			validateReport := child.Validate
			child.Validate = func(report value.Map) error {
				if validateReport != nil {
					if err := validateReport(report); err != nil {
						return err
					}
				}
				return r.validateFormatEffects(child.ID, patch.Effects, code)
			}
		}
		out, e := r.Engine.execute(ctx, child, nil)
		if e != nil || !outcomeSatisfied(out) || fixConcerns(out) || len(value.List(out.Report["findings"])) > 0 {
			return errors.Join(e, errors.New("focused managed CI repair unfinished"))
		}
		request.commitImplementation = out.NativeEvidence
		if len(request.commitImplementation) == 0 || request.commitImplementation["output_contract"] != record["implementation_output"] {
			return errors.New("CI repair lacks immutable native implementation evidence")
		}
		if err = updateCIRepair(ctx, request, record, value.Map{"phase": "implemented", "implementation": out.NativeEvidence}); err != nil {
			return err
		}
	}
	request.ID = task
	request.ciCommitReview = record["commit_assessment_output"] == tasks.StructuredCIRepairCommitAssessmentVersion
	request.ciCommitReviewGuidance = value.String(record["commit_assessment_guidance"])
	plan, err := r.PrepareDevelopmentCommits(ctx, request)
	if err != nil {
		return err
	}
	if plan.ID == "" || plan.After.Head == pin.Pull.Head {
		return errors.New("CI repair produced no new owned commit")
	}
	if err = r.publishCIRepair(ctx, request, pin, plan, record); err != nil {
		return err
	}
	return nil
}

// A code fix may edit the formatter's output. In that case require the
// exact replacement and every subsequent modification in this task's history.
func (r *Runtime) validateFormatEffects(id string, effects []fileEffect, code bool) error {
	var rows []value.Map
	for _, effect := range effects {
		data, mode, err := storageReadRepair(r.Directory, effect.Path)
		if err != nil || mode != effect.Mode {
			return errors.Join(err, errors.New("remote formatter target missing or mode changed"))
		}
		actual, formatted := value.Hash(data), value.Hash([]byte(effect.Content))
		if actual == formatted {
			continue
		}
		if !code || actual == effect.Expected {
			return errors.New("remote formatter replacements were not applied exactly")
		}
		if rows == nil {
			key := tasks.Key(r.Effects.Subject, id, "dk-workflows-go:leaf", nil)
			rows, err = r.Effects.SourceEdits(key)
			if err != nil {
				return err
			}
		}
		last := effect.Expected
		applied := false
		for _, row := range rows {
			intent := value.Obj(value.Obj(row["envelope"])["intent"])
			if value.Obj(row["observation"])["disposition"] != "applied" || intent["directory"] != r.Directory {
				continue
			}
			for _, raw := range value.List(intent["changes"]) {
				change := value.Obj(raw)
				if change["path"] != effect.Path && change["previous_path"] != effect.Path {
					continue
				}
				if change["kind"] != "modify" || change["before"] != last || !value.Equal(change["before_mode"], effect.Mode) || !value.Equal(change["after_mode"], effect.Mode) || !applied && change["after"] != formatted {
					return errors.New("code repair did not follow the exact remote formatter replacement")
				}
				last, applied = value.String(change["after"]), true
			}
		}
		if !applied || last != actual {
			return errors.New("missing managed edits after remote formatting")
		}
	}
	return nil
}

// Keep source reads under the same regular-file and byte bounds as managed edits.
func storageReadRepair(directory, path string) ([]byte, uint32, error) {
	data, info, err := storage.ReadRegular(filepath.Join(directory, path), 8<<20)
	if err != nil {
		return nil, 0, err
	}
	return data, uint32(info.Perm()), nil
}

func (r *Runtime) waitCIRepairRounds(ctx context.Context, request Request) (Outcome, error) {
	request, err := r.attachDevelopment(ctx, request)
	if err != nil {
		return Outcome{}, err
	}
	if err = r.reconcileCIRepairs(ctx, request); err != nil {
		return Outcome{ID: request.ID, State: "blocked", Report: value.Map{"complete": false, "recovery": "inspect private publication journal; pending effects are never resent"}}, err
	}
	for {
		out, waitErr := r.observeCI(ctx, request)
		snapshot := value.Obj(out.Report["ci"])
		failedRound := (snapshot["result"] == "failure" || snapshot["result"] == "known_flakes") && value.Equal(snapshot["round_version"], 1)
		// Standalone observers retain the original failure and commit receipt.
		// They must still reconcile pending effects before polling.
		_, canRepair := r.ciRepairOwner(ctx)
		if waitErr == nil || request.development == nil || !failedRound || !canRepair {
			if request.resumeCIRepair != "" {
				out.State, out.Complete = "blocked", false
				out.Report = value.Merge(out.Report, value.Map{"complete": false})
				return out, errors.Join(waitErr, ci.ErrImplementationRound)
			}
			return out, waitErr
		}
		pin, err := r.ObserveBoundary(ctx, "ci", request)
		if err != nil {
			return out, err
		}
		if pin.Pull.Head != snapshot["head"] {
			return out, errors.New("CI failure head changed before diagnosis")
		}
		if err = r.repairCIFailure(ctx, request, pin, snapshot); err != nil {
			out.State = "blocked"
			out.Complete = false
			out.Report = value.Merge(out.Report, value.Map{"complete": false, "recovery": value.Map{"workflow": request.development.ID, "detail": err.Error()}})
			return out, err
		}
		// Every repair or rerun returns to the ordinary observer on live exact head
		// and attempt. Old stage pins cannot substitute for the newly published head.
		request.Inputs = value.Merge(request.Inputs, value.Map{})
		delete(request.Inputs, "head")
		delete(request.Inputs, "rerun_operation")
		request.lifecycle = nil
		request.resumeCIRepair = ""
	}
}
