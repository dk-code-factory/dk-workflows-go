package workflow

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestDevelopmentAssessmentProjectsArbitraryCriterionRows(t *testing.T) {
	t.Parallel()
	const contract = tasks.StructuredDevelopmentAssessmentVersion
	original := value.Merge(issueAssessment(), value.Map{"evidence": []any{"issue:7"}})
	rubric := value.Obj(value.List(original["rubrics"])[0])
	anchors := value.Obj(rubric["anchors"])["quality"]
	rubric["weights"] = value.Map{"proof/retention": 25, "quality:α": 75}
	rubric["anchors"] = value.Map{"proof/retention": anchors, "quality:α": anchors}
	wire := fixtureAssessmentRows(original)
	original["summary"] = wire["summary"]
	hash := value.MustDigest(wire)
	goReport, err := developmentAssessmentReport(wire, contract)
	if err != nil || !value.Equal(goReport, original) || value.MustDigest(wire) != hash {
		t.Fatalf("projection changed report semantics or native wire bytes: %v", err)
	}
	if _, err := developmentAssessmentReport(wire, nil); err == nil {
		t.Fatal("legacy raw assessment accepted structured criterion rows")
	}
	if got, err := developmentAssessmentReport(original, nil); err != nil || !value.Equal(got, original) {
		t.Fatalf("legacy raw rubric maps changed: %v", err)
	}

	for _, tc := range []struct {
		name  string
		alter func(value.Map, []any, value.Map)
	}{
		{"duplicate IDs", func(_ value.Map, rows []any, row value.Map) { row["id"] = value.Obj(rows[1])["id"] }},
		{"missing criterion ID", func(_ value.Map, _ []any, row value.Map) { delete(row, "id") }},
		{"extra row value", func(_ value.Map, _ []any, row value.Map) { row["extra"] = "unexpected" }},
		{"malformed weight", func(_ value.Map, _ []any, row value.Map) { row["weight"] = "25" }},
		{"invalid weight total", func(_ value.Map, _ []any, row value.Map) { row["weight"] = 24 }},
		{"missing anchor", func(_ value.Map, _ []any, row value.Map) { delete(value.Obj(row["anchors"]), "50") }},
		{"legacy map alongside rows", func(rubric value.Map, _ []any, _ value.Map) { rubric["weights"] = value.Map{} }},
		{"missing rows", func(rubric value.Map, _ []any, _ value.Map) { delete(rubric, "criteria") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			changed := value.Obj(value.Clone(wire))
			rubric := value.Obj(value.List(changed["rubrics"])[0])
			rows := value.List(rubric["criteria"])
			tc.alter(rubric, rows, value.Obj(rows[0]))
			if _, err := developmentAssessmentReport(changed, contract); err == nil {
				t.Fatal("invalid structured assessment was accepted")
			}
		})
	}
}

func TestStructuredDevelopmentAssessmentCompactGuidancePinsExecution(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("a", 32)
	original := Request{ID: id + "/issue-alternatives/assessment", Role: "reviewer", BehaviorRole: "assessment",
		Invocation: config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"},
		policyRoot: id, originalComparison: true, structuredAssessment: true}
	worker := &SDKWorker{Provider: agents.Claude, Model: "claude-fixture"}
	prior := worker.ExecutionIdentity(original, "offline")
	legacyGuide := " Return the native structured assessment. Use distinct criterion IDs within each rubric, positive integer weights totaling 100 and explicit 0/50/100 anchor text. Feature rubrics exclude low_loc, low_intrusiveness and change_volume. Keep scope, rationale, constraints and evidence concise without omitting material facts. Leave options and selection for later stages. Keep native text and structured output within 8 KiB each; omit progress commentary and fences."
	if boundedDevelopmentReportGuide(original) != legacyGuide || prior["development_assessment_prompt"] != nil {
		t.Fatal("retained structured assessment changed its original guide or identity")
	}
	compact := original
	compact.compactAssessment = true
	current := worker.ExecutionIdentity(compact, "offline")
	if !value.Equal(current, value.Merge(prior, value.Map{"development_assessment_prompt": developmentAssessmentCompactPrompt})) {
		t.Fatal("compact guidance did not pin only its own execution version")
	}
	guide := boundedDevelopmentReportGuide(compact)
	for _, expected := range []string{"one short measurable condition", "each material fact once", "short exact source, result or report-field reference", "all material constraints, counterevidence and gaps", "at most 7 KiB", "a hard 8 KiB limit"} {
		if !strings.Contains(guide, expected) {
			t.Errorf("compact assessment guide is missing %q", expected)
		}
	}
	compact.retainedCompletionCheck = true
	if worker.ExecutionIdentity(compact, "offline")["development_assessment_prompt"] != nil || boundedDevelopmentReportGuide(compact) != "" {
		t.Fatal("completion check acquired the primary assessment guide")
	}
}
