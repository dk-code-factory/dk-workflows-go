package tasks

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestNativeProofBindingAndIndependence(t *testing.T) {
	t.Parallel()
	components := value.Map{"native_review": value.Map{"schema": 2, "required": true, "skill_version": "1", "passes": []any{value.Map{"role": "standards", "drivers": []any{}}}}, "skill": value.Map{"identity": "review:code-review", "resources": value.Map{"skill": "hash"}}}
	claim := value.Map{"id": "claim", "fingerprint": "fp", "provenance": value.Map{}}
	observed, e := NativeBinding(components, claim)
	if e != nil {
		t.Fatal(e)
	}
	original := []byte("original review")
	observed["availability"], observed["inventory_complete"] = "available", true
	observed["invocation"] = value.Map{"handle": "root", "state": "completed", "output_sha256": value.Hash(original), "receipt": "terminal"}
	pass := value.Map{"role": "standards", "handle": "child", "parent": "root", "state": "completed", "output": "independent output", "spawn_receipt": "spawn", "terminal_receipt": "terminal", "drivers": []any{}}
	observed["passes"] = []any{pass}
	check := func() value.Map {
		b, e := value.Canonical(observed)
		if e != nil {
			t.Fatal(e)
		}
		return AssessNative(components, claim, original, b)
	}
	if p := check(); p != nil {
		t.Fatal(p)
	}
	pass["handle"] = "root"
	if p := check(); p["code"] != "nonindependent_pass" {
		t.Fatal(p)
	}
	pass["handle"] = "child"
	observed["fingerprint"] = "changed"
	if p := check(); p["code"] != "binding_mismatch" {
		t.Fatal(p)
	}
}
func TestUnobservedNativeResultCannotBecomeComplete(t *testing.T) {
	t.Parallel()
	s, spec, _ := testStore(t)
	spec["native_review"] = value.Map{"schema": 2, "required": true, "skill_version": "1", "passes": []any{}}
	c, e := CaptureSpec(context.Background(), spec)
	if e != nil {
		t.Fatal(e)
	}
	started, e := s.Start(context.Background(), c, StartOptions{})
	if e != nil {
		t.Fatal(e)
	}
	finished, e := s.Finish(context.Background(), c, value.String(value.Obj(started["claim"])["id"]), []byte("claims complete"), value.Map{"complete": true, "findings": []any{}}, "complete")
	if e != nil || finished["status"] != "incomplete" || finished["reusable"] != false {
		t.Fatal(finished, e)
	}
	manifest, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	entry := value.Obj(value.Obj(manifest["entries"])[c.Key])
	saved, err := s.Saved(entry)
	if err != nil || saved["diagnostic"] != nil || value.MustDigest(saved) != value.Obj(entry["result"])["hash"] {
		t.Fatal(saved, err)
	}
	for _, report := range []value.Map{finished, s.Describe(c, entry)} {
		d := value.Obj(report["diagnostic"])
		if d["code"] != "execution_evidence_missing" || !value.Equal(value.Obj(d["action"])["artifacts"], []string{c.Key}) {
			t.Fatal(report)
		}
	}
}

func TestNativeDiagnosticCauses(t *testing.T) {
	t.Parallel()
	_, err := NativeBinding(nil, nil)
	if err == nil || value.Obj(diagnostics.Failure(err)["diagnostic"])["code"] != "execution_contract_missing" {
		t.Fatal(err)
	}
	for problem, code := range map[string]string{"missing_contract": "execution_contract_missing", "unavailable_provenance": "execution_evidence_missing", "malformed_provenance": "execution_evidence_invalid"} {
		cause := nativeProblem(context.Canceled, value.Map{"code": problem})
		if value.Obj(diagnostics.Failure(cause)["diagnostic"])["code"] != code {
			t.Fatal(cause)
		}
	}
}

func TestStructuredDevelopmentAssessmentReceiptRequiresNativeBoundedChannels(t *testing.T) {
	t.Parallel()
	report := value.Map{"complete": true, "summary": "The original structured result."}
	receipt := value.Map{"provider": "claude", "text": "Ancillary narrative.", "structured": report}
	output, err := nativeReceiptOutput(receipt, true, StructuredDevelopmentAssessmentVersion)
	if err != nil || value.Hash(output) != value.MustDigest(report) {
		t.Fatalf("the original structured channel was not selected: %v", err)
	}
	for _, changed := range []value.Map{
		{"provider": "codex"},
		{"text": string(output), "structured": nil},
		{"text": strings.Repeat("x", 8193)},
		{"structured": value.Map{"complete": true, "summary": strings.Repeat("x", 8193)}},
	} {
		if _, err := nativeReceiptOutput(value.Merge(receipt, changed), true, StructuredDevelopmentAssessmentVersion); err == nil {
			t.Fatal("an inadmissible native assessment receipt was accepted")
		}
	}
}

func TestNativeDriverEvidence(t *testing.T) {
	t.Parallel()
	commands := []any{[]any{"inspect", "file"}, []any{"check"}}
	components := value.Map{"native_review": value.Map{"schema": 1, "skill_version": "1", "passes": []any{value.Map{"role": "standards", "drivers": commands}}}, "skill": value.Map{"identity": "review:code-review", "resources": value.Map{}}}
	claim := value.Map{"id": "claim", "fingerprint": "fp", "provenance": value.Map{}}
	observed, err := NativeBinding(components, claim)
	if err != nil {
		t.Fatal(err)
	}
	original := []byte("review")
	root := value.Map{"handle": "root", "state": "completed", "output_sha256": value.Hash(original), "receipt": "terminal"}
	observed["availability"], observed["invocation"], observed["tool_observations"] = "available", root, false
	const report = `NATIVE_REVIEW_DRIVERS_JSON=[{"argv":["inspect","file"],"state":"completed","exit_code":0},{"argv":["check"],"state":"completed","exit_code":0}]`
	pass := value.Map{"role": "standards", "handle": "child", "parent": "root", "state": "completed", "output": report, "spawn_receipt": "spawn", "terminal_receipt": "terminal"}
	observed["passes"] = []any{pass}
	check := func(want string) {
		t.Helper()
		raw, err := value.Canonical(observed)
		if err != nil {
			t.Fatal(err)
		}
		got := AssessNative(components, claim, original, raw)
		if value.String(got["code"]) != want {
			t.Fatalf("want %q, got %v", want, got)
		}
	}
	for _, sep := range []string{"\r", "\r\n", "\n", "\v", "\f", "\x1c", "\x1d", "\x1e", "\u0085", "\u2028", "\u2029"} {
		pass["output"] = "summary" + sep + report
		check("")
		pass["output"] = report + sep + "summary\n" + report
		check("missing_driver_report")
	}
	for _, invalid := range []string{"false", "0.0", "1", "null"} {
		pass["output"] = strings.Replace(report, `"exit_code":0`, `"exit_code":`+invalid, 1)
		check("missing_driver_report")
	}
	pass["output"] = "NATIVE_REVIEW_DRIVERS_JSON={"
	check("malformed_provenance")
	pass["output"] = report
	observed["tool_observations"] = true
	check("unavailable_provenance")
	observed["inventory_complete"] = true
	check("malformed_provenance")
	first := value.Map{"call_id": "a", "handle": "child", "state": "completed", "exit_code": 0, "output": "ok", "receipt": "observed", "argv": commands[0]}
	second := value.Obj(value.Clone(first))
	second["call_id"], second["argv"] = "b", commands[1]
	for _, tools := range []bool{true, false} {
		observed["tool_observations"] = tools
		pass["drivers"] = []any{first}
		check("missing_driver")
		pass["drivers"] = []any{nil, second}
		check("malformed_provenance")
		pass["drivers"] = []any{second, first}
		check("missing_driver")
		pass["drivers"] = []any{first, second}
		check("")
		for key, bad := range map[string]any{"call_id": "a", "handle": "root", "exit_code": 1, "output": " ", "receipt": 0.0, "state": "running"} {
			saved := second[key]
			second[key] = bad
			check("incomplete_driver")
			second[key] = saved
		}
	}
	root["receipt"] = 0.0
	check("malformed_provenance")
}
