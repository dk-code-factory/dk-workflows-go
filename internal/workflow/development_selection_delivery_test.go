package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestBoundedDevelopmentSelectionRetainsExactReports(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	assessment := issueAssessment()
	assessment["evidence"] = []any{"issue:7"}
	assessment["summary"] = strings.Repeat("Assessment detail. ", 275)
	assessment["complete"] = true
	assessment["findings"] = []any{"Source-backed assessment detail."}
	smallest := issueSolution("small", "smallest", 70)
	smallest["feasible"] = false
	smallest["material_doubts"] = []any{"An edge remains unsupported."}
	alternative := issueSolution("other", "alternative", 90)
	compared, err := alternatives.AssessedComparison(value.Map{
		"rubric": "whole", "target_revision": "pinned-target", "alternative_coverage": "Both available approaches.",
		"solutions": []any{smallest, alternative}, "evidence": []any{"issue:7"},
		"summary": strings.Repeat("Comparison detail. ", 335), "complete": true,
	}, assessment, "whole", "pinned-target", false)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{
		ID: "workflow/issue-alternatives/selection-0", Role: "reviewer", BehaviorRole: "selection", originalComparison: true,
		Invocation: config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"},
		Inputs: value.Map{
			"target_revision": "pinned-target", "requirements": value.Map{"source": "issue:7"},
			"alternatives_options": value.Map{"selection": value.Map{"mode": "semi-manual", "min_score_gap": 5}},
		},
		decisionDelivery: &decisionAssignmentDelivery{sources: map[string]decisions.Source{}},
	}
	rows := []any{}
	for i := range 17 {
		rows = append(rows, value.Map{"decision": value.Map{"id": fmt.Sprintf("commitment-%d", i), "revision": 1, "status": "provisional",
			"constraint": strings.Repeat("Preserve every selected requirement. ", 40), "scope": value.Map{"statement": "Selected fixture paths."},
			"sources": []string{"fixture-proof"}}, "applicability": "applicable"})
	}
	request = request.withControllerEvidence("repository_decisions", value.Map{"commitments": rows,
		"proof_source_fingerprint": value.MustDigest(request.decisionDelivery.sources)})
	request = request.withControllerEvidence("assessment", assessment).withControllerEvidence("comparison", compared)
	original := value.MustDigest(request.Inputs)
	worker := &SDKWorker{Provider: agents.Claude, Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}
	// The comparison role keeps both supplied reports in this synthetic input.
	// This reproduces the former assignment size under the same preflight cap.
	unprojected := request
	unprojected.BehaviorRole = "comparison"
	if _, _, err := worker.Prepare(ctx, unprojected); err == nil || !strings.Contains(err.Error(), "fresh-worker target context") {
		t.Fatalf("fixture does not reproduce the overcrowded unprojected input: %v", err)
	}
	if worker.ExecutionIdentity(request, "test")["development_selection_delivery"] != developmentSelectionDeliveryVersion ||
		worker.ExecutionIdentity(unprojected, "test")["development_selection_delivery"] != nil {
		t.Fatal("selection delivery identity changed outside the bounded selection role")
	}
	checkDelivery := func(req Request) {
		t.Helper()
		agent, wire, err := worker.Prepare(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := value.Object([]byte(wire[strings.IndexByte(wire, '{'):]))
		if err != nil {
			t.Fatal(err)
		}
		inputs := value.Obj(payload["inputs"])
		projection := value.Obj(inputs["comparison"])
		if !value.Equal(projection["weights"], compared["weights"]) || !value.Equal(projection["anchors"], compared["anchors"]) || !value.Equal(inputs["requirements"], request.Inputs["requirements"]) ||
			!value.Equal(inputs["alternatives_options"], request.Inputs["alternatives_options"]) ||
			strings.Contains(wire, "Assessment detail.") || strings.Contains(wire, "Comparison detail.") {
			t.Fatal("native wire omitted selection inputs or repeated the retained reports")
		}
		inlined, originals := value.List(projection["solutions"]), value.List(compared["solutions"])
		if len(inlined) != len(originals) || len(inlined) != 2 {
			t.Fatal("projection hid compared solutions")
		}
		for i, raw := range inlined {
			option, original := value.Obj(raw), value.Obj(originals[i])
			for _, field := range []string{"id", "kind", "approach", "feasible", "feasibility_reason", "material_doubts", "ratings", "rating_evidence", "total", "complexity", "intrusiveness"} {
				if !value.Equal(option[field], original[field]) {
					t.Fatalf("inline option %d changed field %s", i, field)
				}
			}
			for _, field := range []string{"min", "expected", "max"} {
				if !value.Equal(value.Obj(option["production_loc"])[field], value.Obj(original["production_loc"])[field]) {
					t.Fatalf("inline option %d changed LOC %s", i, field)
				}
			}
		}
		if req.retainedCompletionCheck {
			primary := value.Obj(value.Obj(value.Obj(inputs["primary_assignment"])["request"])["inputs"])
			if value.Obj(primary["comparison"])["delivery_reference"] != "inputs.comparison" ||
				value.Obj(primary["assessment"])["delivery_reference"] != "inputs.assessment" {
				t.Fatal("completion wire did not retain exact predecessor references")
			}
		}
		reader := validationTool(t, agent.Tools, "read_assigned_alternatives_report")
		if _, err := reader.Execute(ctx, []byte(`{"report":"unassigned","offset":0}`)); err == nil {
			t.Fatal("reader admitted an unassigned report")
		}
		ref := value.Obj(value.Obj(value.Obj(inputs["alternatives_report_delivery"])["reports"])["assessment"])
		if !strings.Contains(wire, `"paged_fields":["complete","findings"`) {
			t.Fatal("predecessor did not advertise omitted findings")
		}
		page, err := reader.Execute(ctx, []byte(`{"report":"assessment","field":"findings","offset":0}`))
		got := value.Obj(page)
		want, _ := value.Canonical(assessment["findings"])
		if err != nil || got["data"] != string(want) || got["report_sha256"] != ref["sha256"] ||
			got["sha256"] != value.Hash(want) || got["next_offset"] != nil {
			t.Fatalf("targeted field read lost exact evidence under the assignment budget: %v", err)
		}
		if _, err := reader.Execute(ctx, []byte(`{"report":"assessment","field":"other-report","offset":0}`)); err == nil {
			t.Fatal("reader admitted an unassigned section")
		}
	}
	checkDelivery(request)
	check := request
	check.retainedCompletionCheck = true
	check.Inputs = value.Merge(request.Inputs, value.Map{
		"primary_assignment": value.Map{"request": value.Map{"inputs": request.Inputs}},
		"primary_report":     value.Map{"complete": false, "summary": "Review incomplete."},
	})
	checkDelivery(check)

	// Reassemble both complete reports directly through the pager. In a native
	// session the controller still charges every page against cumulative context.
	cfg := agents.AgentConfig{}
	sharedOptions := value.Map{"inputs": request.Inputs, "options": request.Inputs["alternatives_options"]}
	if err := deliverDevelopmentSelection(request, &cfg, sharedOptions); err != nil {
		t.Fatal(err)
	}
	if got := value.Obj(value.Obj(sharedOptions["inputs"])["alternatives_options"])["delivery_reference"]; got != "options" ||
		!value.Equal(sharedOptions["options"], request.Inputs["alternatives_options"]) {
		t.Fatal("identical prepared controls were not preserved through their top-level reference")
	}
	reader := validationTool(t, cfg.Tools, "read_assigned_alternatives_report")
	for _, name := range []string{"assessment", "comparison"} {
		var collected strings.Builder
		want, err := value.Canonical(request.Inputs[name])
		if err != nil {
			t.Fatal(err)
		}
		for offset := 0; ; {
			args, _ := value.Canonical(value.Map{"report": name, "offset": offset})
			page, err := reader.Execute(ctx, args)
			if err != nil {
				t.Fatal(err)
			}
			native, err := json.Marshal(page)
			row := value.Obj(page)
			if err != nil || len(native) > decisions.PageBytes || row["sha256"] != value.Hash(want) ||
				value.Int(row["offset"]) != offset || value.Int(row["total_bytes"]) != len(want) {
				t.Fatal("assigned report page has a different hash, offset or size")
			}
			collected.WriteString(value.String(row["data"]))
			if row["next_offset"] == nil {
				break
			}
			next := value.Int(row["next_offset"])
			if next <= offset || next != collected.Len() {
				t.Fatal("assigned report page did not advance")
			}
			offset = next
		}
		if collected.String() != string(want) {
			t.Fatal("paging changed or truncated the captured report")
		}
	}
	if value.MustDigest(request.Inputs) != original {
		t.Fatal("SDK wire preparation rewrote durable controller inputs")
	}
	changed := request
	changed.Inputs = value.Merge(request.Inputs, value.Map{"comparison": value.Map{"solutions": []any{}}})
	if _, _, err := worker.Prepare(ctx, changed); err == nil || !strings.Contains(err.Error(), "exact controller-captured comparison") {
		t.Fatalf("changed comparison reached native delivery: %v", err)
	}
}
