package value

import (
	"encoding/json"
	"fmt"
	"testing"
)

var normalizationBenchmarkResult any
var normalizationBenchmarkBytes []byte

// Construct representative retained manifests and reviewer reports before timing.
func normalizationManifest(count int) (Map, Map) {
	entries := make(Map, count)
	for i := 0; i < count; i++ {
		entries[fmt.Sprintf("task-%03d", i)] = Map{
			"task":    Map{"id": fmt.Sprintf("review-%03d", i), "kind": "review", "scope": []any{"internal/workflow", "internal/tasks"}},
			"claim":   Map{"id": fmt.Sprintf("claim-%03d", i), "run": "run-123", "cycle": "cycle-2"},
			"outcome": "complete",
			"saved":   Map{"path": fmt.Sprintf("artifacts/review-%03d.json", i), "size": json.Number("2048"), "verified": true},
			"checks":  []any{Map{"id": "independent", "outcome": "complete", "report": Map{"complete": true, "findings": []any{}}}},
			"options": Map{"timeout_seconds": json.Number("600.0"), "retry": false},
		}
	}
	base := Map{"version": 2, "repository": "github.com/example/project", "entries": entries, "extensions": Map{"retained": true}}
	layer := Map{"entries": Map{"task-000": Map{"options": Map{"timeout_seconds": json.Number("900.0")}}}, "extensions": Map{"updated": true}}
	return base, layer
}

func normalizationReport(count int) (Map, Map) {
	findings := make([]any, count)
	for i := range findings {
		findings[i] = Map{
			"id": fmt.Sprintf("finding-%03d", i), "severity": "medium", "type": "logic",
			"title":    "Changed input requires current verification",
			"body":     "Reopen the retained artifact and check its current contents before accepting the result.",
			"location": Map{"path": "internal/workflow/controller.go", "line": i + 10, "side": "RIGHT"},
			"evidence": []any{Map{"source": "code", "verified": true, "confidence": 0.95}, Map{"source": "test", "elapsed_seconds": json.Number("0.125")}},
		}
	}
	base := Map{"complete": true, "findings": findings, "summary": Map{"checked": count, "scope": []any{"implementation", "tests"}}, "completion_evidence": []any{Map{"kind": "independent-review", "accepted": true}}}
	layer := Map{"summary": Map{"checked": count + 1}, "completion_evidence": []any{Map{"kind": "validation", "accepted": true}}}
	return base, layer
}

func BenchmarkNormalization(b *testing.B) {
	for _, shape := range []struct {
		name    string
		sizes   []int
		fixture func(int) (Map, Map)
	}{
		{"manifest", []int{1, 10, 50}, normalizationManifest},
		{"report", []int{1, 10, 100}, normalizationReport},
	} {
		for _, size := range shape.sizes {
			b.Run(fmt.Sprintf("%s-%d", shape.name, size), func(b *testing.B) {
				base, layer := shape.fixture(size)
				b.Run("Canonical", func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						result, err := Canonical(base)
						if err != nil {
							b.Fatal(err)
						}
						normalizationBenchmarkBytes = result
					}
				})
				b.Run("Clone", func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						normalizationBenchmarkResult = Clone(base)
					}
				})
				b.Run("Merge", func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						normalizationBenchmarkResult = Merge(base, layer)
					}
				})
			})
		}
	}
}

func BenchmarkNormalizationFallback(b *testing.B) {
	values := make(map[string]int, 50)
	list := make([]float64, 50)
	for i := range list {
		values[fmt.Sprintf("field-%03d", i)] = i
		list[i] = float64(i) + 0.5
	}
	for _, input := range []struct {
		name  string
		value any
	}{{"typed-map", values}, {"typed-list", list}} {
		b.Run(input.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				result, err := Canonical(input.value)
				if err != nil {
					b.Fatal(err)
				}
				normalizationBenchmarkBytes = result
			}
		})
	}
}
