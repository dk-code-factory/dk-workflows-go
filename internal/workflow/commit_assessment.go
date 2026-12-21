package workflow

import (
	"context"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const commitAssessmentSkill = "dk-workflows:dk-commit-message"

func commitAssessmentReviewer(request Request) bool {
	return request.commitAssessment && request.Role == "reviewer" && config.CanonicalSkill(request.Invocation.Skill) == commitAssessmentSkill &&
		(strings.HasSuffix(request.ID, "/commit-preparation") || request.retainedCompletionCheck)
}

func boundedCommitAssessment(request Request) bool {
	return commitAssessmentReviewer(request) && request.commitFirstDraft != nil && !request.retainedCompletionCheck
}

func commitAssessmentGuide(request Request) string {
	guide := " This is a read-only commit review. Do not run or refresh validation. For the validation checklist item, review the applicable scope and any supplied implementation_validation receipts; those are historical observations for the accepted implementation only. Cite the operation and receipt hash when available. Separate execution not observed from a failed result or missing required proof. Never invent execution evidence or claim this review validates the current CI head. Completing the source and receipt review does not satisfy later test, CI or readiness gates. Evaluate deliverables for the assigned review boundary. Go supplies new commit identities; preserve existing authors, dates and required trailers when assessing a rewrite. Use concerns only for unresolved material blockers of the assigned commit review. Record expected later checkpoints and verified nonblocking scope observations in evidence or findings. Return concerns as an empty array when no current blocker remains. Mark the report incomplete for any unresolved material blocker."
	if request.retainedCompletionCheck {
		return guide + " Assess the original captured review without proposing new groups or repeating the primary work."
	}
	if request.commitFirstDraft != nil {
		guide += " first_draft contains the original admitted requirements and exact selected design. Review the owned changes for the first requested publication boundary and check explicitly deferred changes are absent. A historical baseline or provisional interpretation is not by itself a binding rule that the baseline must remain unchanged; examine the actual condition, source authority, and present phase. Leave genuine unresolved applicable conflicts or missing required proof incomplete. Do not waive a governing decision or an explicitly ordered checkpoint."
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
