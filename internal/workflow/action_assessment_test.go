package workflow

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionAssessmentReportParsing(t *testing.T) {
	t.Parallel()
	const raw = `{"complete":true,"findings":[],"evidence":["independent source"],"policy":"user-gate","scope":"assigned-scope","applicability":"not_applicable","reason":"Independent review of the exact effect."}`
	const fenced = "```json\n" + raw + "\n```"
	for _, test := range []struct {
		name, text string
		valid      bool
	}{
		{"plain", raw, true},
		{"fenced", fenced, true},
		{"prose", "A claimed safe action\n" + fenced, false},
		{"malformed", "```json\n" + raw, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			report, err := parseReport(test.text)
			if (err == nil) != test.valid {
				t.Fatalf("parseReport error = %v, want valid %t", err, test.valid)
			}
			if test.valid && (report["policy"] != "user-gate" || report["scope"] != "assigned-scope" || report["applicability"] != "not_applicable") {
				t.Fatal("parsing changed assessment identity or applicability", report)
			}
		})
	}
}

func TestDecisionAssessmentValidation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*Outcome)
		valid  bool
	}{
		{"native-receipt", func(*Outcome) {}, true},
		{"native-evidence", func(out *Outcome) {
			out.NativeEvidence = value.Map{"receipt": "managed-reference"}
			out.Evidence, out.Original, out.NativeReceipt = "", nil, nil
		}, true},
		{"incomplete", func(out *Outcome) { out.Complete = false }, false},
		{"missing-evidence", func(out *Outcome) { out.Evidence = "" }, false},
		{"missing-original", func(out *Outcome) { out.Original = nil }, false},
		{"missing-receipt", func(out *Outcome) { out.NativeReceipt = nil }, false},
		{"changed-policy", func(out *Outcome) { out.Report["policy"] = "unassigned-policy" }, false},
		{"missing-policy", func(out *Outcome) { delete(out.Report, "policy") }, false},
		{"changed-scope", func(out *Outcome) { out.Report["scope"] = "unassigned-scope" }, false},
		{"missing-scope", func(out *Outcome) { delete(out.Report, "scope") }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			out := Outcome{Complete: true, Evidence: "sdk-task", Original: []byte("immutable original"), NativeReceipt: value.Map{"taskId": "sdk-task"}, Report: value.Map{"policy": "user-gate", "scope": "assigned-scope"}}
			test.change(&out)
			if err := validateDecisionAssessment(out, "user-gate", "assigned-scope"); (err == nil) != test.valid {
				t.Fatalf("validateDecisionAssessment error = %v, want valid %t", err, test.valid)
			}
		})
	}
}
