package workflow

import (
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func ciRepairImplementation(request Request) bool {
	return request.structuredCIRepairImplementation && request.Role == "implementation" && request.Invocation.Skill == "" &&
		!request.retainedCompletionCheck && request.commitController != nil && request.commitController.development != nil &&
		strings.HasPrefix(request.ID, request.commitController.development.ID+"/ci-repair/") && strings.HasSuffix(request.ID, "/implementation") &&
		request.hasControllerEvidence(ciDiagnosisEvidence) && request.hasControllerEvidence("diagnosis")
}

func ciRepairImplementationOutputSchema() value.Map {
	schema := developmentCompletionOutputSchema()
	fields := value.Obj(schema["properties"])
	findings := value.Obj(fields["findings"])
	findings["description"] = "Only still-unresolved material defects in the assigned repair. Put the resolved CI failure, applied edits and verification results in evidence."
	fields["concerns"] = value.Map{"type": "array", "items": value.Map{"type": "string"},
		"description": "Only unresolved material blockers for this implementation. Include unavailable required proof or failed current validation; use an empty array when none remain."}
	schema["required"] = []string{"complete", "summary", "findings", "evidence", "checklist", "concerns"}
	return schema
}

func validateCompletedCIRepairReport(report value.Map) error {
	concerns, ok := report["concerns"].([]any)
	if !ok || len(concerns) != 0 || len(value.List(report["findings"])) > 0 {
		return errors.New("completed CI repair must have no unresolved findings or concerns")
	}
	return nil
}

const ciRepairImplementationGuide = " Keep native text and the structured report within 8192 bytes each. Record the resolved failure, applied change, and current validation receipts in evidence. Reserve findings for remaining defects and concerns for remaining material blockers. Use empty arrays when none remain. Report incomplete for unfinished repair, applicable unresolved conflicts, missing required proof, or failed current validation. For assigned local tests, check validation_policy after edits and use refresh_validation if an existing recipe needs refresh. Run only registered operations and cite their exact receipts. Required remote CI remains Go-owned."
