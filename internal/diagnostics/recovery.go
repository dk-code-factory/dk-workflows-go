// Package diagnostics projects transient recovery advice. It never serializes
// provider errors, command output or the referenced evidence itself.
package diagnostics

import (
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var guidance = map[string]string{
	"preparation_invalid":          "Correct the supplied input and prepare again.",
	"configuration_invalid":        "Correct the configuration through the original configuration request and preserve decisions and receipts.",
	"admission_required":           "Complete configuration admission and obtain the required human decisions.",
	"execution_contract_missing":   "Restore the execution contract and rebuild the native assignment.",
	"execution_evidence_invalid":   "Inspect original execution evidence and complete the required native contract.",
	"execution_evidence_missing":   "Recover original terminal observations before marking execution complete.",
	"execution_capability_missing": "Obtain native execution and terminal evidence before completing the assignment.",
	"evidence_missing":             "Restore the missing original evidence before resuming.",
	"evidence_damaged":             "Restore intact original evidence and preserve claims and allowances.",
	"evidence_unavailable":         "Restore access to the original evidence, then inspect again.",
	"active_claim":                 "Reconcile the active claim and any writes before explicit recovery.",
	"definition_required":          "Supply the current definition for this occurrence.",
	"stale_inputs":                 "Rebuild this assignment against current inputs and preserve prior results.",
	"allowance_exhausted":          "Obtain explicit user direction before continuing the retained run.",
	"publication_not_ready":        "Inspect the original operation and current publication requirements before proceeding.",
	"publication_not_dispatched":   "Inspect the prepared operation before authorizing dispatch.",
	"fresh_preparation_required":   "Prepare a new operation after verifying the previous operation had no effect.",
	"artifact_storage":             "Restore private journal storage and reconcile the original operation before retrying.",
	"publication_uncertain":        "Resume the original workflow to reconcile the pending publication before any new dispatch.",
	"unclassified_failure":         "Inspect original inputs, evidence and any previous writes before resuming.",
}

func Condition(code string, artifacts ...string) value.Map {
	message, ok := guidance[code]
	if !ok {
		code = "unclassified_failure"
		message = guidance[code]
	}
	action := value.Map{"kind": "agent_task", "task": message, "artifacts": unique(artifacts)}
	var dispatched any = false
	outcome := "blocked"
	switch code {
	case "allowance_exhausted":
		delete(action, "task")
		action["kind"], action["request"] = "human_input", message
	case "publication_uncertain":
		dispatched, outcome = true, "unknown"
	case "unclassified_failure", "artifact_storage", "publication_not_ready":
		dispatched, outcome = nil, "unknown"
	}
	return value.Map{"code": code, "message": message, "action": action, "dispatched": dispatched, "outcome": outcome}
}

// Controllers supply a typed condition and a private artifact reference.
// A wrapped filesystem error alone cannot establish dispatch state.
type operationFailure interface {
	RecoveryCondition() (string, string)
}

func operationDiagnostic(err error, artifacts []string) value.Map {
	var op operationFailure
	if !errors.As(err, &op) {
		return nil
	}
	code, path := op.RecoveryCondition()
	d := Condition(code, append([]string{path}, artifacts...)...)
	return value.Map{"status": d["outcome"], "diagnostic": d}
}

func Failure(err error, artifacts ...string) value.Map {
	if result := operationDiagnostic(err, artifacts); result != nil {
		return result
	}
	var typed *bound
	if errors.As(err, &typed) {
		d := Condition(typed.code, append(append([]string{}, typed.refs...), artifacts...)...)
		return value.Map{"status": d["outcome"], "diagnostic": d}
	}
	var syntax *json.SyntaxError
	var path *fs.PathError
	code := "unclassified_failure"
	switch {
	case errors.Is(err, fs.ErrNotExist):
		code = "evidence_missing"
	case errors.As(err, &syntax):
		code = "evidence_damaged"
	case errors.As(err, &path), errors.Is(err, fs.ErrPermission):
		code = "evidence_unavailable"
	}
	d := Condition(code, artifacts...)
	d["dispatched"], d["outcome"] = nil, "unknown"
	return value.Map{"status": "blocked", "diagnostic": d}
}
