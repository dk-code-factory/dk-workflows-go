package tasks

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func nativeReceiptPath(loc storage.Locations, id string) (string, error) {
	root, err := loc.Path("tasks")
	if err != nil {
		return "", err
	}
	return nativeReceiptPathAt(root, id)
}
func nativeReceiptPathAt(root, id string) (string, error) {
	if id == "" || filepath.Base(id) != id || id == "." || id == ".." || strings.ContainsAny(id, "/\\\x00") {
		return "", errors.New("invalid native receipt identity")
	}
	return filepath.Join(root, "native-results", id+".json"), nil
}

// SaveNativeReceipt preserves the existing native-results envelope and makes
// terminal bytes immutable. It records SDK evidence, never a model assertion.
func SaveNativeReceipt(ctx context.Context, loc storage.Locations, assignment string, result value.Map) error {
	path, err := nativeReceiptPath(loc, value.String(result["taskId"]))
	if err != nil {
		return err
	}
	unlock, err := storage.Lock(ctx, filepath.Join(filepath.Dir(path), ".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	envelope := value.Map{"assignment": assignment, "result": result}
	if previous, err := storage.Read(path); err == nil {
		if !value.Equal(previous, envelope) {
			return errors.New("immutable native receipt collision")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return storage.Write(path, envelope)
}
func readNativeReceiptPath(ctx context.Context, path, assignment, id string) ([]byte, value.Map, error) {
	return readTerminalReceiptPath(ctx, path, assignment, id, false)
}
func readTerminalReceiptPath(ctx context.Context, path, assignment, id string, failed bool) ([]byte, value.Map, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, nil, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, nil, err
	}
	if filepath.Dir(resolved) != parent {
		return nil, nil, errors.New("native receipt escapes retained store")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	envelope, err := value.Object(raw)
	if err != nil {
		return nil, nil, err
	}
	result := value.Obj(envelope["result"])
	status := value.Obj(result["cost"])["status"]
	terminal := status == "completed" || failed && (status == "failed" || status == "cancelled")
	if len(envelope) != 2 || envelope["assignment"] != assignment || result["taskId"] != id || !terminal {
		return nil, nil, errors.New("native receipt does not establish terminal assignment evidence")
	}
	if _, ok := result["text"].(string); !ok {
		return nil, nil, errors.New("native receipt has no original output")
	}
	return raw, result, nil
}

// NativeReceiptOutput projects the output selected by the captured contract.
// Structured output must be present in the SDK result itself. The envelope
// retains both the raw native text and the validated structured value.
func NativeReceiptOutput(result value.Map, structured bool) ([]byte, error) {
	return nativeReceiptOutput(result, structured, nil)
}

func NativeComparisonPartOutput(result value.Map) ([]byte, error) {
	return nativeReceiptOutput(result, true, StructuredComparisonPartVersion)
}

func nativeReceiptOutput(result value.Map, structured bool, contract any) ([]byte, error) {
	text, ok := result["text"].(string)
	if !ok {
		return nil, errors.New("native receipt has no original output")
	}
	if !structured {
		return []byte(text), nil
	}
	report := value.Obj(result["structured"])
	if report == nil || (result["provider"] != "claude" && !(contract == StructuredComparisonPartVersion && result["provider"] == "codex")) {
		return nil, errors.New("SDK receipt has no structured output for its admitted provider")
	}
	output, err := value.Canonical(report)
	if err == nil && contract == StructuredDevelopmentAssessmentVersion && (len(text) > 8*1024 || len(output) > 8*1024) {
		return nil, errors.New("development assessment exceeds reserved 8 KB")
	}
	if err == nil && contract == StructuredCIRepairDiagnosisVersion && (len(text) > 8*1024 || len(output) > 8*1024) {
		return nil, errors.New("native CI diagnosis exceeds reserved 8 KB")
	}
	if err == nil && contract == StructuredCIRepairImplementationVersion && (len(text) > 8*1024 || len(output) > 8*1024) {
		return nil, errors.New("native CI repair implementation exceeds reserved 8 KB")
	}
	if err == nil && contract == StructuredCIRepairCommitAssessmentVersion && (len(text) > 8*1024 || len(output) > 8*1024) {
		return nil, errors.New("native CI repair commit assessment exceeds reserved 8 KB")
	}
	return output, err
}

func NativeReceiptReference(ctx context.Context, loc storage.Locations, assignment, id string, original []byte, native value.Map) (value.Map, error) {
	path, err := nativeReceiptPath(loc, id)
	if err != nil {
		return nil, err
	}
	return nativeReceiptReferencePath(ctx, path, assignment, id, original, native)
}

// PrimaryReceiptReference binds a managed primary to its captured assignment and
// the SDK's immutable authority, independently of caller-built host observations.
func (s *Store) PrimaryReceiptReference(ctx context.Context, c Capture, original []byte, native value.Map) (value.Map, error) {
	id := value.String(native["taskId"])
	path, err := nativeReceiptPathAt(filepath.Dir(s.Root), id)
	if err != nil {
		return nil, err
	}
	version := value.Obj(c.Components["native_review"])["skill_version"]
	ref, err := terminalReceiptReferencePath(ctx, path, value.String(value.Obj(c.Components["task"])["id"]), id, original, native, false, structuredNativeOutput(version), version)
	if receiptVersion := structuredReceiptVersion(version); err == nil && receiptVersion != "" {
		ref["output_contract"] = receiptVersion
	}
	return ref, err
}
func nativeReceiptReferencePath(ctx context.Context, path, assignment, id string, original []byte, native value.Map) (value.Map, error) {
	return terminalReceiptReferencePath(ctx, path, assignment, id, original, native, false, false, nil)
}
func terminalReceiptReferencePath(ctx context.Context, path, assignment, id string, original []byte, native value.Map, failed, structured bool, contract any) (value.Map, error) {
	raw, result, err := readTerminalReceiptPath(ctx, path, assignment, id, failed)
	if err != nil {
		return nil, err
	}
	output, err := nativeReceiptOutput(result, structured, contract)
	if err != nil || !bytes.Equal(output, original) || !value.Equal(result, native) {
		return nil, errors.New("native receipt differs from original result")
	}
	return value.Map{"file": id + ".json", "hash": value.Hash(raw), "task_id": id, "assignment": assignment, "original_sha256": value.Hash(original)}, nil
}
func ValidateNativeReceipt(ctx context.Context, loc storage.Locations, assignment string, reference value.Map) (value.Map, error) {
	id := value.String(reference["task_id"])
	path, err := nativeReceiptPath(loc, id)
	if err != nil {
		return nil, err
	}
	return validateNativeReceiptPath(ctx, path, assignment, reference)
}

// ValidateNativeReceiptOutput returns the exact output field governed by the
// retained reference after verifying the entire immutable SDK envelope.
func ValidateNativeReceiptOutput(ctx context.Context, loc storage.Locations, assignment string, reference value.Map) ([]byte, error) {
	native, err := ValidateNativeReceipt(ctx, loc, assignment, reference)
	if err != nil {
		return nil, err
	}
	version := structuredReceiptVersion(reference["output_contract"])
	return nativeReceiptOutput(native, version != "", version)
}

func validateNativeReceiptPath(ctx context.Context, path, assignment string, reference value.Map) (value.Map, error) {
	structured := structuredReceiptVersion(reference["output_contract"]) != ""
	return validateTerminalReceiptPath(ctx, path, assignment, reference, false, structured)
}

func nativeReferenceFields(reference value.Map, structuredVersion string) bool {
	version, present := reference["output_contract"]
	if structuredVersion != "" {
		return len(reference) == 6 && version == structuredVersion
	}
	return len(reference) == 5 && !present
}

func validateTerminalReceiptPath(ctx context.Context, path, assignment string, reference value.Map, failed, structured bool) (value.Map, error) {
	id := value.String(reference["task_id"])
	var version string
	if structured {
		switch reference["output_contract"] {
		case StructuredDevelopmentAssessmentVersion:
			if structuredDevelopmentAssessmentAssignment.MatchString(assignment) {
				version = StructuredDevelopmentAssessmentVersion
			}
		case StructuredDevelopmentComparisonVersion:
			if structuredComparisonAssignment.MatchString(assignment) {
				version = StructuredDevelopmentComparisonVersion
			}
		case StructuredComparisonPartVersion:
			if structuredComparisonPartAssignment.MatchString(assignment) {
				version = StructuredComparisonPartVersion
			}
		case StructuredPublishedDevelopmentReviewVersion:
			if structuredPublishedReviewAssignment.MatchString(assignment) {
				version = StructuredPublishedDevelopmentReviewVersion
			}
		case StructuredCommitAssessmentVersion:
			if structuredCommitAssessmentAssignment(assignment) {
				version = StructuredCommitAssessmentVersion
			}
		case StructuredInitialDevelopmentVersion:
			if structuredImplementationAssignment(assignment) {
				version = StructuredInitialDevelopmentVersion
			}
		case StructuredCIRepairDiagnosisVersion:
			if structuredCIDiagnosisAssignment.MatchString(assignment) {
				version = StructuredCIRepairDiagnosisVersion
			}
		case StructuredCIRepairImplementationVersion:
			if structuredCIRepairImplementationAssignment.MatchString(assignment) {
				version = StructuredCIRepairImplementationVersion
			}
		case StructuredCIRepairCommitAssessmentVersion:
			if structuredCIRepairCommitAssessmentAssignment.MatchString(assignment) {
				version = StructuredCIRepairCommitAssessmentVersion
			}
		}
	}
	if !nativeReferenceFields(reference, version) || reference["file"] != id+".json" || reference["assignment"] != assignment {
		return nil, errors.New("missing or damaged original native receipt reference")
	}
	raw, result, err := readTerminalReceiptPath(ctx, path, assignment, id, failed)
	if err != nil {
		return nil, err
	}
	output, err := nativeReceiptOutput(result, structured, version)
	if err != nil || value.Hash(raw) != reference["hash"] || value.Hash(output) != reference["original_sha256"] {
		return nil, errors.New("original native receipt changed")
	}
	return result, nil
}

// CompletionAssignment binds one durably admitted round to its native-results
// assignment. It is independent of transport/session IDs and cannot be reused
// by another task or another round.
func CompletionAssignment(key, round string) string { return key + "/completion/" + round }
func (s *Store) completionReceiptReference(ctx context.Context, key, round string, original []byte, native value.Map) (value.Map, error) {
	return s.completionTerminalReference(ctx, key, round, original, native, false)
}
func (s *Store) completionTerminalReference(ctx context.Context, key, round string, original []byte, native value.Map, failed bool) (value.Map, error) {
	id := value.String(native["taskId"])
	path, err := nativeReceiptPathAt(filepath.Dir(s.Root), id)
	if err != nil {
		return nil, err
	}
	ref, err := terminalReceiptReferencePath(ctx, path, CompletionAssignment(key, round), id, original, native, failed, false, nil)
	if err != nil {
		return nil, err
	}
	_, err = s.validateCompletionTerminal(ctx, key, round, ref, failed)
	return ref, err
}
func (s *Store) validateCompletionReceipt(ctx context.Context, key, round string, ref value.Map) (value.Map, error) {
	return s.validateCompletionTerminal(ctx, key, round, ref, false)
}
func (s *Store) validateCompletionTerminal(ctx context.Context, key, round string, ref value.Map, failed bool) (value.Map, error) {
	id := value.String(ref["task_id"])
	path, err := nativeReceiptPathAt(filepath.Dir(s.Root), id)
	if err != nil {
		return nil, err
	}
	native, err := validateTerminalReceiptPath(ctx, path, CompletionAssignment(key, round), ref, failed, false)
	if err != nil {
		return nil, err
	}
	cost := value.Obj(native["cost"])
	if cost["taskId"] != id || !value.Text(native["provider"]) || !value.Text(native["agent"]) || native["provider"] != cost["provider"] || native["agent"] != cost["agent"] {
		return nil, errors.New("completion SDK result and cost identities disagree")
	}
	return native, nil
}
