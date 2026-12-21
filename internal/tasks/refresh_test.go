package tasks

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSplitComparisonRefreshKeepsGoverningAssignment(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"comparison-0", "comparison-evidence-0"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			id := "fixture/issue-alternatives/" + phase
			components := value.Map{"task": value.Map{"id": id}, "skill": value.Map{"identity": "dk-workflows:dk-issue-alternatives"},
				"native_review": value.Map{"schema": 2, "required": true, "skill_version": StructuredComparisonPartVersion}}
			assignment := func(revision string) value.Map {
				return value.Map{
					"request":    value.Map{"id": id, "role": "reviewer", "inputs": value.Map{"target_revision": revision}},
					"configured": value.Map{"selection": "automatic"},
					"execution": value.Map{"provider": "claude", "model": "claude-fixture", "contract": "fixed",
						"development_comparison_output":        StructuredComparisonPartVersion,
						"development_comparison_schema_sha256": value.Hash([]byte(revision))},
				}
			}
			if !sameRefreshAssignment(components, components, assignment("old"), assignment("new")) {
				t.Fatal("authorized split comparison refresh cannot move its derived schema")
			}
			for _, mutation := range []struct {
				section, field, replacement string
			}{
				{"execution", "provider", "codex"},
				{"execution", "model", "another-model"},
				{"execution", "contract", "another-runtime"},
				{"execution", "development_comparison_output", StructuredDevelopmentComparisonVersion},
				{"execution", "development_comparison_schema_sha256", "invalid"},
				{"request", "role", "implementation"},
				{"request", "id", id + "-other"},
				{"configured", "selection", "manual"},
			} {
				updated := assignment("new")
				value.Obj(updated[mutation.section])[mutation.field] = mutation.replacement
				if sameRefreshAssignment(components, components, assignment("old"), updated) {
					t.Errorf("refresh accepted changed %s.%s", mutation.section, mutation.field)
				}
			}
			legacy := func(revision string) (value.Map, value.Map) {
				snapshot := assignment(revision)
				value.Obj(snapshot["execution"])["development_comparison_output"] = StructuredDevelopmentComparisonVersion
				capture := value.Merge(components, value.Map{"native_review": value.Map{"schema": 2, "required": true, "skill_version": StructuredDevelopmentComparisonVersion}})
				return capture, snapshot
			}
			old, oldSnapshot := legacy("old")
			next, nextSnapshot := legacy("new")
			if sameRefreshAssignment(old, next, oldSnapshot, nextSnapshot) {
				t.Fatal("legacy comparison schema ceased to be governing")
			}
		})
	}
}
