package alternatives

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionDraft(t *testing.T) {
	t.Parallel()
	stages, _, add := legacyFixture(t)
	add("assessment", value.Map{"required": true})
	comparison := legacyComparison()
	value.Obj(value.List(comparison["solutions"])[0])["approach"] = "retain\r\n## API"
	add("comparison", comparison)
	add("selection", value.Map{"mode": "auto", "confident": true, "sensitivity": "stable", "choice": "pr", "rejection_reasons": value.Map{"smallest": "lower score"}})
	plan, err := legacyPlan(t.Context(), reviewOwner, reviewOwner, stages)
	if err != nil {
		t.Fatal(err)
	}
	head := "Intro\r\n\r\n~~~\n## Choices\n~~~\n\n## Choices\r\nKeep\r\n\r\n### Architecture decisions ###\r\n"
	tail := "### Other\nKeep this\n\n## End\n"
	req := value.Map{"body": head + "Old\n" + tail, "comparison": "comparison", "selection": "selection"}
	draft, err := decisionDraft(stages, plan, req, "Choices")
	if err != nil {
		t.Fatal(err)
	}
	body := value.String(draft["body"])
	if !strings.HasPrefix(body, head+"\nChosen approach: retain ## API") || !strings.HasSuffix(body, tail) || !strings.Contains(body, "90.0/100. Chosen. supported by diff") || !strings.Contains(body, "60.0/100. Rejected. lower score") {
		t.Fatal(body)
	}
	for _, patch := range []value.Map{{"comparison": "other"}, {"selection": "other"}, {"impact": "other"}, {"body": head + "### Alternatives decisions\n"}, {"body": "## Choices\n## Choices\n"}, {"body": "###### Choices"}, {"body": "~~~\n"}} {
		if _, err := decisionDraft(stages, plan, value.Merge(req, patch), "Choices"); err == nil {
			t.Fatal(patch)
		}
	}
	for _, initial := range []string{"", "intro", "## Choices", "## Choices\nintro\n## End", "Choices\n-------\n"} {
		first, err := replaceDecision(initial, "Choices", "selected")
		if err != nil || !strings.Contains(first, "### Alternatives decisions\n\nselected\n\n") {
			t.Fatal(first, err)
		}
		second, err := replaceDecision(first, "Choices", "selected")
		if err != nil || first != second {
			t.Fatal(first, second, err)
		}
	}
	value.Obj(value.List(comparison["solutions"])[0])["total"] = 99
	if _, err := decisionDraft(stages, plan, req, "Choices"); err == nil {
		t.Fatal("forged score accepted")
	}
}
