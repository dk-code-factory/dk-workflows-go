package tasks

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// StructuredInvestigationVersion selects the original SDK result field for
// controller-owned Claude repository investigation schemas.
const StructuredInvestigationVersion = "repository-decisions-claude-structured-v1"

// StructuredDevelopmentAssessmentVersion binds the original structured Claude assessment.
const StructuredDevelopmentAssessmentVersion = "development-assessment-claude-structured-v1"

// StructuredDevelopmentComparisonVersion binds a managed comparison to the
// original Claude structured result alongside its retained native text.
const StructuredDevelopmentComparisonVersion = "development-comparison-claude-structured-v1"

// StructuredComparisonPartVersion binds a native option analysis or its evidence verification.
const StructuredComparisonPartVersion = "development-comparison-parts-structured-v1"

// StructuredInitialDevelopmentVersion binds the first bounded Claude draft
// implementation to the structured field of its retained native receipt.
const StructuredInitialDevelopmentVersion = "initial-development-claude-structured-v1"

// StructuredCommitAssessmentVersion binds a bounded managed commit review to
// its original SDK structured report without replacing the retained text.
const StructuredCommitAssessmentVersion = "commit-assessment-claude-structured-v1"

// StructuredPublishedDevelopmentReviewVersion binds the original structured
// output of the read-only reviewer in its associated managed draft iteration.
const StructuredPublishedDevelopmentReviewVersion = "published-development-review-claude-structured-v1"

// StructuredCIRepairDiagnosisVersion binds the original structured failed-job classification.
const StructuredCIRepairDiagnosisVersion = "managed-ci-diagnosis-claude-structured-v1"

// StructuredCIRepairImplementationVersion binds a managed repair to the
// original structured field of its Claude implementation receipt.
const StructuredCIRepairImplementationVersion = "managed-ci-implementation-claude-structured-v1"

// StructuredCIRepairCommitAssessmentVersion binds a repair commit reviewer to
// the original structured result of its exact managed CI assignment.
const StructuredCIRepairCommitAssessmentVersion = "managed-ci-commit-assessment-claude-structured-v1"

func structuredNativeOutput(version any) bool {
	return version == StructuredInvestigationVersion || structuredReceiptVersion(version) != ""
}

func structuredReceiptVersion(version any) string {
	switch version {
	case StructuredDevelopmentAssessmentVersion:
		return StructuredDevelopmentAssessmentVersion
	case StructuredDevelopmentComparisonVersion:
		return StructuredDevelopmentComparisonVersion
	case StructuredComparisonPartVersion:
		return StructuredComparisonPartVersion
	case StructuredInitialDevelopmentVersion:
		return StructuredInitialDevelopmentVersion
	case StructuredCommitAssessmentVersion:
		return StructuredCommitAssessmentVersion
	case StructuredPublishedDevelopmentReviewVersion:
		return StructuredPublishedDevelopmentReviewVersion
	case StructuredCIRepairDiagnosisVersion:
		return StructuredCIRepairDiagnosisVersion
	case StructuredCIRepairImplementationVersion:
		return StructuredCIRepairImplementationVersion
	case StructuredCIRepairCommitAssessmentVersion:
		return StructuredCIRepairCommitAssessmentVersion
	default:
		return ""
	}
}

var structuredDevelopmentAssessmentAssignment = regexp.MustCompile(`^[0-9a-f]{32}/issue-alternatives/assessment$`)
var structuredComparisonAssignment = regexp.MustCompile("/issue-alternatives/comparison-(0|[1-9][0-9]*)$")
var structuredComparisonPartAssignment = regexp.MustCompile(`/issue-alternatives/comparison-(evidence-)?(0|[1-9][0-9]*)$`)
var structuredPublishedReviewAssignment = regexp.MustCompile("^[0-9a-f]{32}/pr-iteration/own_pr/(0|[1-9][0-9]*)$")
var structuredCIDiagnosisAssignment = regexp.MustCompile("^[0-9a-f]{32}/ci-repair/[0-9a-f]{64}/diagnosis$")
var structuredCIRepairImplementationAssignment = regexp.MustCompile("^[0-9a-f]{32}/ci-repair/[0-9a-f]{64}/implementation$")
var structuredCIRepairCommitAssessmentAssignment = regexp.MustCompile("^[0-9a-f]{32}/ci-repair/[0-9a-f]{64}/commit-preparation$")

func structuredImplementationAssignment(assignment string) bool {
	id, ok := strings.CutSuffix(assignment, "/implementation")
	return ok && workflowID.MatchString(id)
}

func structuredCommitAssessmentAssignment(assignment string) bool {
	id, ok := strings.CutSuffix(assignment, "/commit-preparation")
	return ok && workflowID.MatchString(id)
}

func validComparisonPartCapture(components value.Map) bool {
	return value.Obj(components["skill"])["identity"] == "dk-workflows:dk-issue-alternatives" &&
		structuredComparisonPartAssignment.MatchString(value.String(value.Obj(components["task"])["id"])) &&
		value.Obj(components["go_external_review"]) == nil
}

var legacyReview = regexp.MustCompile(`(^|[-_:])review($|[-_:])`)

func NativeContract(m value.Map) error {
	schema := value.Int(m["schema"])
	if (schema != 1 && schema != 2) || !value.Equal(m["schema"], schema) {
		return errors.New("native_review requires schema 1 or 2")
	}
	if schema == 2 {
		required, ok := m["required"].(bool)
		if !ok {
			return errors.New("schema 2 requires boolean required")
		}
		fields := 2
		if required {
			fields = 4
		}
		if len(m) != fields {
			return errors.New("native_review fields must match declared evidence requirement")
		}
		if !required {
			return nil
		}
	}
	if !value.Text(m["skill_version"]) || value.List(m["passes"]) == nil {
		return errors.New("skill version and complete pass list required")
	}
	roles := map[string]bool{}
	for _, raw := range value.List(m["passes"]) {
		p := value.Obj(raw)
		role := value.String(p["role"])
		if !value.Text(role) || roles[role] || value.List(p["drivers"]) == nil {
			return errors.New("unique roles and driver lists required")
		}
		roles[role] = true
		commands := map[string]bool{}
		for _, raw := range value.List(p["drivers"]) {
			argv := value.List(raw)
			if len(argv) == 0 {
				return errors.New("nonempty driver argv required")
			}
			for _, arg := range argv {
				if !value.Text(arg) {
					return errors.New("nonempty argv strings required")
				}
			}
			digest := value.MustDigest(argv)
			if commands[digest] {
				return errors.New("duplicate driver")
			}
			commands[digest] = true
		}
	}
	return nil
}
func NativeRequired(components value.Map) (bool, error) {
	if raw, ok := components["native_review"]; ok {
		m := value.Obj(raw)
		if e := NativeContract(m); e != nil {
			return false, e
		}
		if m["skill_version"] == StructuredInvestigationVersion &&
			(value.Obj(components["skill"])["identity"] != config.RepoDecisions || value.Obj(components["go_external_review"]) != nil) {
			return false, errors.New("structured investigation evidence requires a native repository-decisions assignment")
		}
		if m["skill_version"] == StructuredDevelopmentAssessmentVersion &&
			(value.Obj(components["skill"])["identity"] != "dk-workflows:dk-issue-alternatives" ||
				!structuredDevelopmentAssessmentAssignment.MatchString(value.String(value.Obj(components["task"])["id"])) ||
				components["subject_kind"] != "repository" || components["pr"] != nil || components["go_external_review"] != nil) {
			return false, errors.New("structured development assessment requires its native managed repository reviewer")
		}
		if m["skill_version"] == StructuredDevelopmentComparisonVersion &&
			(value.Obj(components["skill"])["identity"] != "dk-workflows:dk-issue-alternatives" ||
				!structuredComparisonAssignment.MatchString(value.String(value.Obj(components["task"])["id"])) ||
				value.Obj(components["go_external_review"]) != nil) {
			return false, errors.New("structured comparison evidence requires a native managed issue-alternatives assignment")
		}
		if m["skill_version"] == StructuredComparisonPartVersion && !validComparisonPartCapture(components) {
			return false, errors.New("structured comparison part requires a native managed issue-alternatives assignment")
		}
		if m["skill_version"] == StructuredInitialDevelopmentVersion &&
			(value.Obj(components["skill"])["identity"] != "dk-workflows-go:leaf" ||
				!structuredImplementationAssignment(value.String(value.Obj(components["task"])["id"])) ||
				components["subject_kind"] != "repository" ||
				value.Obj(components["go_external_review"]) != nil) {
			return false, errors.New("structured implementation evidence requires a native managed initial draft assignment")
		}
		if m["skill_version"] == StructuredCommitAssessmentVersion &&
			(value.Obj(components["skill"])["identity"] != "dk-workflows:dk-commit-message" ||
				!structuredCommitAssessmentAssignment(value.String(value.Obj(components["task"])["id"])) ||
				value.Obj(components["go_external_review"]) != nil) {
			return false, errors.New("structured commit assessment requires a native managed commit-preparation assignment")
		}
		if m["skill_version"] == StructuredPublishedDevelopmentReviewVersion &&
			(value.Obj(components["skill"])["identity"] != "dk-workflows-go:leaf" || !value.Text(components["pr"]) ||
				!structuredPublishedReviewAssignment.MatchString(value.String(value.Obj(components["task"])["id"])) ||
				value.Obj(components["go_external_review"]) != nil) {
			return false, errors.New("structured published development review requires an associated native own-PR reviewer")
		}
		if m["skill_version"] == StructuredCIRepairDiagnosisVersion &&
			(value.Obj(components["skill"])["identity"] != "dk-workflows-go:leaf" || !value.Text(components["pr"]) ||
				!structuredCIDiagnosisAssignment.MatchString(value.String(value.Obj(components["task"])["id"])) ||
				value.Obj(components["go_external_review"]) != nil) {
			return false, errors.New("structured CI diagnosis requires a native managed failed-PR reviewer")
		}
		if m["skill_version"] == StructuredCIRepairImplementationVersion &&
			(value.Obj(components["skill"])["identity"] != "dk-workflows-go:leaf" || !value.Text(components["pr"]) ||
				!structuredCIRepairImplementationAssignment.MatchString(value.String(value.Obj(components["task"])["id"])) ||
				value.Obj(components["go_external_review"]) != nil) {
			return false, errors.New("structured CI repair requires a native managed PR implementation")
		}
		if m["skill_version"] == StructuredCIRepairCommitAssessmentVersion &&
			(value.Obj(components["skill"])["identity"] != "dk-workflows:dk-commit-message" || !value.Text(components["pr"]) ||
				!structuredCIRepairCommitAssessmentAssignment.MatchString(value.String(value.Obj(components["task"])["id"])) ||
				value.Obj(components["go_external_review"]) != nil) {
			return false, errors.New("structured CI repair commit assessment requires its native managed PR reviewer")
		}
		return value.Int(m["schema"]) == 1 || m["required"] == true, nil
	}
	task := value.String(value.Obj(components["task"])["id"])
	skill := strings.Split(value.String(value.Obj(components["skill"])["identity"]), "@")[0]
	parts := strings.Split(skill, ":")
	skill = parts[len(parts)-1]
	return task == "finding-verification" || strings.HasPrefix(task, "finding-verification:") || legacyReview.MatchString(task) || strings.HasPrefix(skill, "code-review"), nil
}
func NativeBinding(components, claim value.Map) (value.Map, error) {
	expected := value.Obj(components["native_review"])
	if expected == nil {
		return nil, diagnostics.Bind(errors.New("missing native execution contract"), "execution_contract_missing")
	}
	if e := NativeContract(expected); e != nil {
		return nil, e
	}
	required, e := NativeRequired(components)
	if e != nil || !required {
		return nil, errors.New("native execution evidence not required")
	}
	return value.Map{"schema": 1, "source": "native-host", "claim": claim["id"], "fingerprint": claim["fingerprint"], "skill_identity": value.Obj(components["skill"])["identity"], "skill_version": expected["skill_version"], "resources": value.MustDigest(value.Obj(components["skill"])["resources"]), "pins": claim["provenance"]}, nil
}
func diagnostic(code string) value.Map {
	return value.Map{"code": code, "reason": "Native execution observations do not establish the captured requirements"}
}
func observedReceipt(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case json.Number:
		// Zero is empty regardless of decimal, signed or exponent notation.
		n, _ := v.Float64()
		return n != 0
	case string:
		return len(v) > 0
	case []any:
		return len(v) > 0
	case value.Map:
		return len(v) > 0
	default:
		return !value.Equal(v, 0)
	}
}
func reportedDrivers(output string, commands []any) (bool, error) {
	const marker = "NATIVE_REVIEW_DRIVERS_JSON="
	var reports []string
	// Match the terminal line boundaries of the pinned splitlines reader.
	lines := strings.FieldsFunc(output, func(r rune) bool {
		return strings.ContainsRune("\n\r\v\f\x1c\x1d\x1e\u0085\u2028\u2029", r)
	})
	for _, line := range lines {
		if strings.HasPrefix(line, marker) {
			reports = append(reports, strings.TrimPrefix(line, marker))
		}
	}
	if len(reports) != 1 {
		return false, nil
	}
	v, e := value.Decode([]byte(reports[0]))
	if e != nil {
		return false, e
	}
	list := value.List(v)
	if list == nil || len(list) != len(commands) {
		return false, nil
	}
	for n, raw := range list {
		m := value.Obj(raw)
		if !value.Equal(m["argv"], commands[n]) || m["state"] != "completed" || !value.Equal(m["exit_code"], 0) {
			return false, nil
		}
	}
	return true, nil
}

// AssessNative validates supplied host observations, never model assertions.
// It preserves the historical native-host contract instead of fabricating
// native-child handles for independently scheduled Go worker agents.
func AssessNative(components, claim value.Map, original, evidence []byte) value.Map {
	expected := value.Obj(components["native_review"])
	if expected == nil {
		return diagnostic("missing_contract")
	}
	binding, e := NativeBinding(components, claim)
	if e != nil {
		return diagnostic("malformed_provenance")
	}
	if evidence == nil {
		return diagnostic("unavailable_provenance")
	}
	observed, e := value.Object(evidence)
	if e != nil {
		return diagnostic("malformed_provenance")
	}
	if observed["availability"] != "available" {
		return diagnostic("unavailable_provenance")
	}
	for k, v := range binding {
		if !value.Equal(observed[k], v) {
			return diagnostic("binding_mismatch")
		}
	}
	root := value.Obj(observed["invocation"])
	rootHandle := value.String(root["handle"])
	if rootHandle == "" || !observedReceipt(root["receipt"]) {
		return diagnostic("malformed_provenance")
	}
	if root["state"] != "completed" || root["output_sha256"] != value.Hash(original) {
		return diagnostic("incomplete_invocation")
	}
	if marker, exists := observed["sdk_result"]; exists && !value.Equal(marker, 1) {
		return diagnostic("malformed_provenance")
	}
	if external := value.Obj(components["go_external_review"]); external != nil {
		if problem := assessReviewReceipt(components, claim, root, external); problem != nil {
			return problem
		}
	} else if sdkInvocation(components, observed) {
		receipt := value.Obj(root["receipt"])
		cost := value.Obj(receipt["cost"])
		ref := value.Obj(root["native_result"])
		assignment := value.String(value.Obj(components["task"])["id"])
		structured := structuredNativeOutput(expected["skill_version"])
		output, outputErr := nativeReceiptOutput(receipt, structured, expected["skill_version"])
		if receipt["taskId"] != rootHandle || outputErr != nil || !bytes.Equal(output, original) || cost["status"] != "completed" || cost["taskId"] != rootHandle || !value.Text(receipt["provider"]) || !value.Text(receipt["agent"]) || cost["provider"] != receipt["provider"] || cost["agent"] != receipt["agent"] {
			return diagnostic("sdk_receipt_mismatch")
		}
		_, marked := observed["sdk_result"]
		_, referenced := root["native_result"]
		if !value.Text(assignment) || (structured || marked || referenced) &&
			(!nativeReferenceFields(ref, structuredReceiptVersion(expected["skill_version"])) ||
				ref["assignment"] != assignment || ref["task_id"] != rootHandle || ref["file"] != rootHandle+".json" ||
				!workflowHash.MatchString(value.String(ref["hash"])) || ref["original_sha256"] != value.Hash(original)) {
			return diagnostic("sdk_authority_mismatch")
		}
	}
	toolObservations := true
	if v, ok := observed["tool_observations"]; ok {
		b, valid := v.(bool)
		if !valid {
			return diagnostic("malformed_provenance")
		}
		toolObservations = b
	}
	if toolObservations && observed["inventory_complete"] != true {
		return diagnostic("unavailable_provenance")
	}
	passes := value.List(observed["passes"])
	if passes == nil {
		return diagnostic("malformed_provenance")
	}
	wanted := value.List(expected["passes"])
	if len(passes) != len(wanted) {
		return diagnostic("missing_pass")
	}
	roles := map[string]value.Map{}
	handles := map[string]bool{rootHandle: true}
	for _, raw := range passes {
		m := value.Obj(raw)
		role := value.String(m["role"])
		if m == nil {
			return diagnostic("malformed_provenance")
		}
		if roles[role] != nil {
			return diagnostic("missing_pass")
		}
		roles[role] = m
	}
	calls := map[string]bool{}
	for _, raw := range wanted {
		requirement := value.Obj(raw)
		item := roles[value.String(requirement["role"])]
		if item == nil {
			return diagnostic("missing_pass")
		}
		handle := value.String(item["handle"])
		if handle == "" || handles[handle] || item["parent"] != rootHandle {
			return diagnostic("nonindependent_pass")
		}
		handles[handle] = true
		if item["state"] != "completed" || !value.Text(item["output"]) {
			return diagnostic("incomplete_pass")
		}
		if !observedReceipt(item["spawn_receipt"]) || !observedReceipt(item["terminal_receipt"]) {
			return diagnostic("malformed_provenance")
		}
		commands := value.List(requirement["drivers"])
		if !toolObservations && len(commands) > 0 {
			reported, err := reportedDrivers(value.String(item["output"]), commands)
			if err != nil {
				return diagnostic("malformed_provenance")
			}
			if !reported {
				return diagnostic("missing_driver_report")
			}
		}
		if _, ok := item["drivers"]; !ok && !toolObservations {
			continue
		}
		drivers := value.List(item["drivers"])
		if drivers == nil {
			return diagnostic("malformed_provenance")
		}
		if len(drivers) != len(commands) {
			return diagnostic("missing_driver")
		}
		for n, raw := range drivers {
			driver := value.Obj(raw)
			if driver == nil {
				return diagnostic("malformed_provenance")
			}
			if !value.Equal(driver["argv"], commands[n]) {
				return diagnostic("missing_driver")
			}
			call := value.String(driver["call_id"])
			if call == "" || calls[call] || driver["handle"] != handle || driver["state"] != "completed" || !value.Equal(driver["exit_code"], 0) || !value.Text(driver["output"]) || !observedReceipt(driver["receipt"]) {
				return diagnostic("incomplete_driver")
			}
			calls[call] = true
		}
	}
	return nil
}
func sdkInvocation(components, observed value.Map) bool {
	if _, exists := observed["sdk_result"]; exists {
		return true
	}
	if _, exists := value.Obj(observed["invocation"])["native_result"]; exists {
		return true
	}
	version := value.Obj(components["native_review"])["skill_version"]
	if version == "go-leaf-0.1.0" || version == "repository-decisions-v1" || structuredNativeOutput(version) {
		return true
	}
	receipt := value.Obj(value.Obj(observed["invocation"])["receipt"])
	for _, field := range []string{"taskId", "text", "cost", "provider", "agent"} {
		if _, exists := receipt[field]; exists {
			return true
		}
	}
	return false
}

func (s *Store) assessNative(components, claim value.Map, original, evidence []byte) value.Map {
	if problem := AssessNative(components, claim, original, evidence); problem != nil {
		return problem
	}
	observed, _ := value.Object(evidence)
	if value.Obj(components["go_external_review"]) != nil || !sdkInvocation(components, observed) {
		// External observations are authenticated by the Go transport before
		// receipt admission. They do not have an SDK receipt file.
		return nil
	}
	root := value.Obj(observed["invocation"])
	ref := value.Obj(root["native_result"])
	id := value.String(value.Obj(root["receipt"])["taskId"])
	path, err := nativeReceiptPathAt(filepath.Dir(s.Root), id)
	if err != nil {
		return diagnostic("sdk_authority_mismatch")
	}
	assignment := value.String(value.Obj(components["task"])["id"])
	var native value.Map
	if _, marked := observed["sdk_result"]; !marked && ref == nil {
		// Older SDK host records retain the entire receipt in their immutable
		// original. Validate that exact value against authority; never reinterpret
		// an incomplete SDK map as an opaque historical host receipt.
		_, native, err = readNativeReceiptPath(context.Background(), path, assignment, id)
	} else {
		structured := structuredNativeOutput(value.Obj(components["native_review"])["skill_version"])
		native, err = validateTerminalReceiptPath(context.Background(), path, assignment, ref, false, structured)
	}
	if err != nil || !value.Equal(native, root["receipt"]) {
		return diagnostic("sdk_authority_mismatch")
	}
	return nil
}

func (s *Store) savedNativeDiagnostic(c Capture, saved value.Map) value.Map {
	required, e := NativeRequired(c.Components)
	if e != nil {
		return diagnostic("malformed_provenance")
	}
	if !required {
		return nil
	}
	native := value.Obj(saved["native_execution"])
	var evidence []byte
	if native["evidence"] != nil {
		evidence, e = base64.StdEncoding.Strict().DecodeString(value.String(native["evidence"]))
		if e != nil {
			return diagnostic("malformed_provenance")
		}
	}
	original, e := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
	if e != nil {
		return diagnostic("malformed_provenance")
	}
	return s.assessNative(c.Components, value.Map{"id": saved["claim"], "fingerprint": saved["fingerprint"], "provenance": saved["provenance"], "go_external_review": saved["go_external_review"]}, original, evidence)
}

// Native problems are retained in their original vocabulary. Project the
// recovery condition only when returning a report or a typed error.
func nativeRecoveryCode(problem value.Map) string {
	switch problem["code"] {
	case "missing_contract":
		return "execution_contract_missing"
	case "unavailable_provenance":
		return "execution_evidence_missing"
	default:
		return "execution_evidence_invalid"
	}
}
func nativeProblem(err error, problem value.Map) error {
	return diagnostics.Bind(err, nativeRecoveryCode(problem))
}
func nativeGuidance(problem value.Map, key string) value.Map {
	return diagnostics.Condition(nativeRecoveryCode(problem), key)
}
