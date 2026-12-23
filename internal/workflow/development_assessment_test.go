package workflow

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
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
