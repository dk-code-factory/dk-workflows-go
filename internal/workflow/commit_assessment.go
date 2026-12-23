package workflow

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

const commitAssessmentSkill = "dk-workflows:dk-commit-message"
const ciRepairCommitReviewInput = "ci_repair_commit_review"
const ciRepairCommitPostFailureVersion = "post-failure-purpose-v1"
const firstDraftCompletionControl = "go_first_draft_commit_completion"

func commitAssessmentReviewer(request Request) bool {
	return request.commitAssessment && request.Role == "reviewer" && config.CanonicalSkill(request.Invocation.Skill) == commitAssessmentSkill &&
		(strings.HasSuffix(request.ID, "/commit-preparation") || request.retainedCompletionCheck)
}

func boundedCommitAssessment(request Request) bool {
	return commitAssessmentReviewer(request) && (request.commitFirstDraft != nil || ciRepairCommitReviewer(request)) && !request.retainedCompletionCheck
}

// Pin delivery before the first admission of this exact child. Existing
// unpinned commit reviews retain the original capture on continuation.
func (r *Runtime) pinFirstDraftCompletion(ctx context.Context, request Request) (bool, error) {
	if r.PR != "" || request.ciCommitReview || request.commitFirstDraft == nil || !boundedCommitAssessment(request) {
		return false, nil
	}
	worker, ok := r.Engine.Worker.(*ManagedWorker)
	if !ok {
		return false, nil
	}
	sdk, ok := worker.Worker.(*SDKWorker)
	if !ok {
		return false, nil
	}
	provider, _ := sdk.selection(request)
	var enabled bool
	err := r.Engine.Lifecycle.PolicyControl(ctx, func(control value.Map) error {
		if pin, exists := control[firstDraftCompletionControl]; exists {
			if !value.Equal(pin, tasks.FirstDraftCommitCompletionVersion) || provider != agents.Claude {
				return errors.New("unsupported retained first-draft commit completion delivery")
			}
			enabled = true
			return nil
		}
		if provider == agents.Claude && value.Obj(control["tasks"])[request.ID] == nil {
			control[firstDraftCompletionControl] = tasks.FirstDraftCommitCompletionVersion
			enabled = true
		}
		return nil
	})
	return enabled, err
}

func (r *Runtime) firstDraftCompletionProof(ctx context.Context, task string, native value.Map) (*tasks.CommitAssessmentCompletion, error) {
	var key string
	if err := r.Engine.Lifecycle.InspectPolicies(ctx, func(control value.Map) error {
		row := value.Obj(value.Obj(control["tasks"])[task])
		if row["state"] != "succeeded" {
			return errors.New("first-draft commit completion has no accepted workflow checkpoint")
		}
		key = value.String(value.Obj(row["consumed"])["managed_key"])
		return nil
	}); err != nil {
		return nil, err
	}
	return r.Engine.Worker.(*ManagedWorker).Store.CommitAssessmentCompletion(ctx, key, task, native)
}

func canCompactFirstDraftCompletion(request Request, provider agents.Provider) bool {
	return provider == agents.Claude && request.firstDraftCompletion && request.retainedCompletionCheck &&
		request.commitFirstDraft != nil && commitAssessmentReviewer(request)
}

// Reference only equal input values after the normal delivery steps. The exact
// captured assignment and the full retained primary report remain untouched.
func deliverFirstDraftCompletionReferences(payload value.Map) bool {
	inputs := maps.Clone(value.Obj(payload["inputs"]))
	primary := maps.Clone(value.Obj(inputs["primary_assignment"]))
	request := maps.Clone(value.Obj(primary["request"]))
	original := maps.Clone(value.Obj(request["inputs"]))
	changed := false
	for name, prior := range original {
		if prior != nil && value.Equal(prior, inputs[name]) {
			original[name] = value.Map{"delivery_reference": "inputs." + name}
			changed = true
		}
	}
	if changed {
		request["inputs"] = original
		primary["request"] = request
		inputs["primary_assignment"] = primary
		payload["inputs"] = inputs
	}
	return changed
}

func ciRepairCommitReviewer(request Request) bool {
	scope := value.Obj(request.Inputs[ciRepairCommitReviewInput])
	return request.ciCommitReview && request.commitFirstDraft == nil && commitAssessmentReviewer(request) && request.hasControllerEvidence(ciRepairCommitReviewInput) &&
		scope["published_series_sha256"] == value.MustDigest(request.Inputs["whole_series"]) &&
		scope["candidate_workspace_sha256"] == value.MustDigest(request.Inputs["workspace"])
}

func (r *Runtime) bindCIRepairCommitReview(ctx context.Context, child, parent Request, publishedHead string, before gitstate.WorkspaceSnapshot, series value.Map) (Request, error) {
	failure := parent.ciFailureRound
	if !publishedReviewObjectID.MatchString(publishedHead) || publishedHead != failure["head"] || publishedHead != series["head"] ||
		publishedHead != before.Head || !publishedReviewObjectID.MatchString(value.String(series["tree"])) || len(value.List(failure["workflows"])) == 0 {
		return child, errors.New("CI repair commit review requires the exact failed published series and pending owned worktree")
	}
	scope := value.Map{
		"failed_workflows": failure["workflows"], "published_head": publishedHead, "published_tree": series["tree"],
		"published_series_sha256": value.MustDigest(series), "candidate_workspace_sha256": value.MustDigest(value.Clone(before)),
	}
	if parent.ciCommitReviewGuidance == ciRepairCommitPostFailureVersion {
		purpose, err := r.ciRepairCommitPurpose(ctx, parent)
		if err != nil {
			return child, err
		}
		scope["guidance"], scope["post_failure_purpose"] = ciRepairCommitPostFailureVersion, purpose
	}
	child.ciCommitReview = true
	return child.withControllerEvidence(ciRepairCommitReviewInput, scope), nil
}

// Join the same verified issue proof that authorizes development iteration to
// this phase's immutable failed head, attempts and owned candidate snapshot.
func (r *Runtime) ciRepairCommitPurpose(ctx context.Context, request Request) (value.Map, error) {
	authority := request.development
	if authority == nil || authority.Current == nil || authority.Control == nil || authority.Original.SelectedDevelopment == nil {
		return nil, errors.New("CI repair commit review lacks authenticated original development purpose")
	}
	if err := authority.Current(ctx); err != nil {
		return nil, err
	}
	evidence := value.Obj(request.Inputs["development_alternatives"])
	if !request.hasControllerEvidence("development_alternatives") {
		// A previous controller can inherit private authority without its projection.
		var err error
		evidence, err = r.DevelopmentAlternatives(ctx)
		if err != nil {
			return nil, err
		}
	}
	proof := value.Obj(evidence["proof"])
	if value.MustDigest(evidence) != authority.Evidence || value.Obj(evidence["origin"])["request"] != authority.ID || proof["request"] != authority.ID {
		return nil, errors.New("CI repair commit review original development scope changed; needs-refresh")
	}
	requirements := plugin.RequirementEvidence(*authority.Original.SelectedDevelopment)
	if value.MustDigest(requirements) != proof["requirements"] {
		// A legitimately re-evaluated issue may differ from its first admission.
		// Only expose the current requirements validated by the retained proof.
		var err error
		requirements, err = plugin.CurrentDevelopment(ctx, r.Locations, authority.ID, r.API)
		if err != nil || value.MustDigest(requirements) != proof["requirements"] {
			return nil, errors.Join(err, errors.New("CI repair commit review requirements changed; needs-refresh"))
		}
	}
	historical := Runtime{Engine: &Engine{Lifecycle: authority.Control}}
	purpose, err := historical.publishedReviewPurpose(authority.ID, authority.Original.Request, requirements, proof)
	if err != nil {
		return nil, err
	}
	purpose["requirements_sha256"], purpose["alternatives_evidence_sha256"] = proof["requirements"], authority.Evidence
	return purpose, nil
}

func reviewSeriesCommitTree(request Request, commit string) string {
	if !publishedReviewObjectID.MatchString(commit) {
		return ""
	}
	for _, row := range value.List(value.Obj(request.Inputs["whole_series"])["commits"]) {
		entry := value.Obj(row)
		if tree := value.String(entry["tree"]); entry["commit"] == commit && publishedReviewObjectID.MatchString(tree) {
			return tree
		}
	}
	return ""
}

func readRepairReviewCommitFile(ctx context.Context, directory, commit, tree, name string, offset, limit int) (value.Map, error) {
	logical, err := publishedReviewPath(name)
	if err != nil || offset < 0 || limit < 0 || limit > 1000 {
		return nil, errors.Join(err, errors.New("invalid published source read"))
	}
	files, err := committedReviewSources(ctx, directory, commit, &[]string{logical}, nil)
	if err != nil {
		return nil, err
	}
	result, err := committedReviewFileLines(ctx, directory, files, logical, name, offset, limit)
	if err != nil {
		return nil, err
	}
	result["source"], result["commit"], result["tree"] = "published_commit", commit, tree
	return result, nil
}

func commitAssessmentGuide(request Request) string {
	guide := " This is a read-only commit review. Do not run or refresh validation. For the validation checklist item, review the applicable scope and any supplied implementation_validation receipts; those are historical observations for the accepted implementation only. Cite the operation and receipt hash when available. Separate execution not observed from a failed result or missing required proof. Never invent execution evidence or claim this review validates the current CI head. Completing the source and receipt review does not satisfy later test, CI or readiness gates. Evaluate deliverables for the assigned review boundary. Go supplies new commit identities; preserve existing authors, dates and required trailers when assessing a rewrite. Use concerns only for unresolved material blockers of the assigned commit review. Record expected later checkpoints and verified nonblocking scope observations in evidence or findings. Return concerns as an empty array when no current blocker remains. Mark the report incomplete for any unresolved material blocker."
	if ciRepairCommitReviewer(request) {
		guide += " Review the pending repair for the exact failed published head and attempt in ci_repair_commit_review. whole_series is existing published history. owned_changes and workspace are the proposed repair before the next commit. read_file without commit reads only the pending worktree. To verify an existing commit's source or message against code, give read_file that exact commit ID from whole_series, within the assigned source scope. A changed pending file cannot contradict the earlier commit's message. Propose new groups for the owned repair unless exact published history independently requires a rewrite, which still needs separate permission."
		if value.Obj(request.Inputs[ciRepairCommitReviewInput])["guidance"] == ciRepairCommitPostFailureVersion {
			guide += " post_failure_purpose binds the original admitted request, verified requirements and selected design to this failed published head and check attempt. Review the pending change at the post-failure repair boundary. If the admitted sequence required that exact published failure before repair, assess its evidence on the published head, then evaluate the pending repair separately. Check the source, status, scope and conditions of repository decisions against this phase. A provisional baseline supported by historical code does not itself prohibit a change required in a later authorized phase. Respect confirmed applicable constraints and explicit checkpoints. Report any genuine unresolved applicable conflict or missing required proof as incomplete."
		}
	}
	if request.retainedCompletionCheck {
		return guide + " Assess the original captured review without proposing new groups or repeating the primary work."
	}
	if request.commitFirstDraft != nil {
		guide += " first_draft contains the original admitted requirements and exact selected design. Review the owned changes for the first requested publication boundary and check explicitly deferred changes are absent. A historical baseline or provisional interpretation is not by itself a binding rule that the baseline must remain unchanged; examine the actual condition, source authority, and present phase. Leave genuine unresolved applicable conflicts or missing required proof incomplete. Do not waive a governing decision or an explicitly ordered checkpoint."
	}
	if request.firstDraftCompletion {
		guide += " Use one checklist row per ID: scope, evidence, validation, and deliverables. Put multiple references in the same row."
	}
	if request.nativeOutputSchema != nil {
		guide += " Return the required checklist, concise evidence, and concerns as strings. Return groups for normal commit preparation or rewrite_groups for a rewrite. Keep both native text and structured output within the 8192-byte limit. Omit progress commentary and fences."
	}
	return guide
}

func commitAssessmentOutputSchema() value.Map {
	schema := developmentCompletionOutputSchema()
	fields := value.Obj(schema["properties"])
	text := value.Map{"type": "string"}
	array := func(items value.Map) value.Map { return value.Map{"type": "array", "items": items} }
	object := func(properties value.Map, required ...string) value.Map {
		return value.Map{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	texts := array(text)
	fields["concerns"] = texts
	fields["groups"] = array(object(value.Map{"paths": texts, "message": text}, "paths", "message"))
	change := object(value.Map{"path": text, "content": text, "mode": value.Map{"type": "integer"}, "delete": value.Map{"type": "boolean"}},
		"path", "content", "mode", "delete")
	fields["rewrite_groups"] = array(object(value.Map{"sources": texts, "changes": array(change), "message": text}, "sources", "changes", "message"))
	return schema
}

var validationReceiptDigest = regexp.MustCompile(`\b[a-f0-9]{64}\b`)

// Carry only the selected test receipts cited by the exact accepted native
// report. This is a read-only observation of previous execution, never a new
// registration, a permission, or a current validation result.
func (r *Runtime) commitImplementationValidation(ctx context.Context, request Request) ([]value.Map, error) {
	profile := request.ValidationProfile
	if profile == nil || len(profile.TargetedTests) == 0 || r.Validation == nil {
		return nil, nil
	}
	ref := request.commitImplementation
	assignment := value.String(ref["assignment"])
	output, err := tasks.ValidateNativeReceiptOutput(ctx, r.Locations, assignment, ref)
	if err != nil {
		return nil, err
	}
	report, err := value.StructuredReport(string(output))
	if err != nil {
		return nil, err
	}
	cited := map[string]bool{}
	add := func(evidence any) {
		for _, item := range value.List(evidence) {
			for _, digest := range validationReceiptDigest.FindAllString(value.String(item), -1) {
				cited[digest] = true
			}
		}
	}
	add(report["evidence"])
	for _, item := range value.List(report["checklist"]) {
		add(value.Obj(item)["evidence"])
	}
	if len(cited) == 0 {
		return nil, nil
	}
	broker := *r.Validation
	broker.PR = r.PR
	store, err := broker.executionStore()
	if err != nil {
		return nil, err
	}
	manifest, err := store.Read()
	if err != nil {
		return nil, err
	}
	var receipts []value.Map
	for _, selected := range profile.TargetedTests {
		operation := GoTestOperationID(selected)
		row := value.Obj(value.Obj(manifest["go_project_executions"])[value.MustDigest([]string{assignment, operation})])
		for _, raw := range value.List(row["attempts"]) {
			attempt := value.Obj(raw)
			link := value.Obj(attempt["result"])
			digest := value.String(link["hash"])
			if attempt["state"] != "terminal" || !cited[digest] {
				continue
			}
			receipt, err := store.ReadProjectExecutionReceipt(ctx, assignment, link)
			if err != nil {
				return nil, err
			}
			receipts = append(receipts, value.Map{
				"operation": operation, "receipt_hash": digest, "execution_id": link["execution_id"],
				"selected_test_ran": receipt["selected_test_ran"], "selected_test_result": receipt["selected_test_result"],
				"exit_status": receipt["exit_status"], "process_started": receipt["process_started"],
				"process_joined": receipt["process_joined"], "inputs_current_at_execution": receipt["inputs_current"],
			})
		}
	}
	return receipts, nil
}
