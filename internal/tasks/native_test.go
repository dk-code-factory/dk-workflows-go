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
