package tasks

import (
	"encoding/base64"
	"errors"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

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
		return nil, errors.New("missing native execution contract")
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
func reportedDrivers(output string, commands []any) bool {
	const marker = "NATIVE_REVIEW_DRIVERS_JSON="
	var reports []string
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, marker) {
			reports = append(reports, strings.TrimPrefix(line, marker))
		}
	}
	if len(reports) != 1 {
		return false
	}
	v, e := value.Decode([]byte(reports[0]))
	if e != nil {
		return false
	}
	list := value.List(v)
	if list == nil || len(list) != len(commands) {
		return false
	}
	for n, raw := range list {
		m := value.Obj(raw)
		if !value.Equal(m["argv"], commands[n]) || m["state"] != "completed" || !value.Equal(m["exit_code"], 0) {
			return false
		}
	}
	return true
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
		if m == nil || roles[role] != nil {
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
		if !toolObservations && len(commands) > 0 && !reportedDrivers(value.String(item["output"]), commands) {
			return diagnostic("missing_driver_report")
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
func savedNativeDiagnostic(c Capture, saved value.Map) value.Map {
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
	return AssessNative(c.Components, value.Map{"id": saved["claim"], "fingerprint": saved["fingerprint"], "provenance": saved["provenance"]}, original, evidence)
}
