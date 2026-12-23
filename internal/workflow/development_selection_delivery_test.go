package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestComparisonCriteriaReferencesOnlyOnPinnedClaudeOptionOverflow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	assessment := issueAssessment()
	assessment["evidence"] = []any{"issue:7"}
	worker := &SDKWorker{Provider: agents.Claude, Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}
	request := Request{
		ID: "workflow/issue-alternatives/comparison-0", Role: "reviewer", BehaviorRole: "comparison", originalComparison: true,
		comparisonPart: comparisonOptionsPart, Checklist: tasks.CompletionChecklist(),
		Invocation: config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"},
	}.withControllerEvidence("assessment", assessment)
	withRequirements := func(req Request, text, same string) Request {
		requirements := value.Map{"text": text, "criteria": []any{
			value.Map{"text": same, "line": 2, "source": "issue:7#body"},
			value.Map{"text": same, "line": 3, "source": "comment:8"},
			value.Map{"text": "Keep both revisions.", "line": 4, "source": "issue:7#body"},
			value.Map{"text": "Keep both revisions. ", "line": 5, "source": "comment:9"},
		}}
		req.Inputs = value.Merge(req.Inputs, value.Map{"requirements": requirements, "target_revision": value.MustDigest(requirements),
			"original_request": text, "rubric": "whole"})
		schema, err := developmentComparisonOutputSchema(req)
		if err != nil {
			t.Fatal(err)
		}
		req.nativeOutputSchema = schema
		return req
	}
	small := withRequirements(request, "Keep both revisions.", "Keep both revisions.")
	old, oldPrompt, err := worker.Prepare(ctx, small)
	if err != nil {
		t.Fatal(err)
	}
	small.compactComparisonCriteria = true
	fresh, freshPrompt, err := worker.Prepare(ctx, small)
	if err != nil || freshPrompt != oldPrompt || fresh.Instructions != old.Instructions || !value.Equal(fresh.OutputSchema, old.OutputSchema) {
		t.Fatal("under-budget comparison delivery changed", err)
	}
	large := strings.Repeat("Keep both revisions. ", 850)
	request = withRequirements(request, large, large)
	if _, _, err = worker.Prepare(ctx, request); !errors.Is(err, errFreshWorkerContext) {
		t.Fatal("retained option comparison was not kept on its existing delivery", err)
	}
	request.compactComparisonCriteria = true
	before := value.MustDigest(request.Inputs)
	agent, wire, err := worker.Prepare(ctx, request)
	if err != nil || !strings.Contains(agent.Instructions, "Follow next_offset and delivery_reference") {
		t.Fatal("pinned comparison could not use an inline delivery reference", err)
	}
	payload, err := value.Object([]byte(wire[strings.IndexByte(wire, '{'):]))
	if err != nil {
		t.Fatal(err)
	}
	inputs := value.Obj(payload["inputs"])
	reqs := value.Obj(inputs["requirements"])
	original := value.Obj(value.Clone(request.Inputs["requirements"]))
	criteria := value.List(reqs["criteria"])
	for i, item := range value.List(original["criteria"]) {
		row := value.Obj(value.Clone(criteria[i]))
		if i < 2 {
			if ref := value.Obj(row["text"]); ref["delivery_reference"] != "inputs.requirements.text" {
				t.Fatalf("missing exact text reference for criterion %d", i)
			}
			row["text"] = reqs["text"]
		}
		if !value.Equal(row, item) {
			t.Fatalf("changed criterion %d text or origin", i)
		}
	}
	if reqs["text"] != large || value.MustDigest(request.Inputs) != before || !value.Equal(agent.OutputSchema, request.nativeOutputSchema) ||
		!value.Equal(value.Obj(inputs["assessment"])["rubrics"], issueAssessment()["rubrics"]) {
		t.Fatal("reference delivery changed durable inputs, the assigned rubric or native report contract")
	}
	if worker.ExecutionIdentity(request, "fixture")["development_comparison_criteria_delivery"] != comparisonCriteriaDeliveryVersion {
		t.Fatal("new option delivery was not captured in execution identity")
	}
	partial := withRequirements(request, large, strings.TrimSpace(large))
	if _, _, err = worker.Prepare(ctx, partial); !errors.Is(err, errFreshWorkerContext) {
		t.Fatal("different criterion text reached bounded dispatch", err)
	}
	oversized := large + large + large
	if _, _, err = worker.Prepare(ctx, withRequirements(request, oversized, oversized)); !errors.Is(err, errFreshWorkerContext) {
		t.Fatal("projected comparison bypassed the fresh-context limit", err)
	}
	codex := &SDKWorker{Provider: agents.Codex, Config: worker.Config}
	if codex.ExecutionIdentity(request, "fixture")["development_comparison_criteria_delivery"] != nil {
		t.Fatal("Claude delivery pin leaked into Codex execution identity")
	}
	if _, _, err = codex.Prepare(ctx, request); !errors.Is(err, errFreshWorkerContext) {
		t.Fatal("Claude delivery fallback changed Codex admission", err)
	}
}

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
		"summary": strings.Repeat("Comparison detail. ", 335), "complete": true, "findings": []any{"A relevant counterexample."},
	}, assessment, "whole", "pinned-target", false)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{
		ID: "workflow/issue-alternatives/selection-0", Role: "reviewer", BehaviorRole: "selection", originalComparison: true,
		Invocation: config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"},
		Inputs: value.Map{
			"target_revision": "pinned-target", "requirements": value.Map{"source": "issue:7", "text": "Original parser requirements."},
			"original_request":     "Original parser requirements.",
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
		if !req.retainedCompletionCheck && !strings.Contains(agent.Instructions, "both rejected_alternatives and rejection_reasons are required") {
			t.Fatal("settled sole-feasible selection omitted either required rejection field")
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
		if req.splitComparisonSelection {
			if value.Obj(inputs["original_request"])["delivery_reference"] != "inputs.requirements.text" ||
				strings.Count(wire, "Original parser requirements.") != 1 {
				t.Fatal("split selector did not preserve the exact original request through one reference")
			}
			for name, report := range map[string]value.Map{"assessment": assessment, "comparison": compared} {
				if value.Obj(inputs[name])["evidence"] != nil {
					t.Fatalf("split selector repeated %s supplemental evidence", name)
				}
				args, _ := value.Canonical(value.Map{"report": name, "offset": 0})
				raw, err := reader.Execute(ctx, args)
				row := value.Obj(raw)
				want, _ := value.Canonical(selectionReportFields(report, []string{"findings", "evidence"}))
				if err != nil || row["representation"] != "selection_evidence" || row["data"] != string(want) ||
					row["report_sha256"] != value.MustDigest(report) {
					t.Fatalf("split selector lost exact %s supplemental evidence: %v", name, err)
				}
			}
			raw, err := reader.Execute(ctx, []byte(`{"report":"comparison","raw":true,"offset":0}`))
			row := value.Obj(raw)
			original, _ := value.Canonical(compared)
			if err != nil || row["sha256"] != value.Hash(original) ||
				!strings.HasPrefix(string(original), value.String(row["data"])) {
				t.Fatalf("split selector lost the full pinned report: %v", err)
			}
		} else if !strings.Contains(wire, `"paged_fields":["complete","findings"`) {
			t.Fatal("predecessor did not advertise omitted findings")
		}
		page, err := reader.Execute(ctx, []byte(`{"report":"assessment","field":"findings","offset":0}`))
		got := value.Obj(page)
		want, _ := value.Canonical(assessment["findings"])
		if err != nil || got["data"] != string(want) || got["report_sha256"] != ref["sha256"] ||
			got["sha256"] != value.Hash(want) || got["next_offset"] != nil {
			t.Fatalf("targeted field read lost exact evidence under the assignment budget: %v", err)
		}
		page, err = reader.Execute(ctx, []byte(`{"report":"comparison","option_id":"small","field":"evidence","offset":0}`))
		optionEvidence, _ := value.Canonical(smallest["evidence"])
		optionPage := value.Obj(page)
		if err != nil || optionPage["data"] != string(optionEvidence) || optionPage["option_id"] != "small" ||
			optionPage["report_sha256"] != value.MustDigest(compared) || optionPage["sha256"] != value.Hash(optionEvidence) {
			t.Fatalf("scoped option read changed exact evidence: %v", err)
		}
		for _, args := range []string{
			`{"report":"assessment","field":"other-report","offset":0}`,
			`{"report":"comparison","option_id":"unassigned","field":"evidence","offset":0}`,
			`{"report":"assessment","option_id":"small","field":"evidence","offset":0}`,
			`{"report":"comparison","option_id":"small","field":"other-field","offset":0}`,
			`{"report":"comparison","option_id":"small","field":"evidence","offset":512}`,
		} {
			if _, err := reader.Execute(ctx, []byte(args)); err == nil {
				t.Fatalf("reader admitted an unassigned section or offset: %s", args)
			}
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
	focused := request
	focused.splitComparisonSelection = true
	if worker.ExecutionIdentity(focused, "test")["development_selection_delivery"] != splitComparisonSelectionDeliveryVersion {
		t.Fatal("focused input delivery was absent from execution identity")
	}
	checkDelivery(focused)
	check.splitComparisonSelection = true
	checkDelivery(check)
	agent, wire, err := worker.Prepare(ctx, check)
	if err != nil {
		t.Fatal(err)
	}
	small, err := value.Object([]byte(wire[strings.IndexByte(wire, '{'):]))
	if err != nil {
		t.Fatal(err)
	}
	if !value.Equal(value.Obj(small["inputs"])["primary_report"], check.Inputs["primary_report"]) {
		t.Fatal("under-budget completion did not retain its original inline report")
	}
	if _, err := validationTool(t, agent.Tools, "read_assigned_alternatives_report").Execute(ctx, []byte(`{"report":"primary_report","offset":0}`)); err == nil {
		t.Fatal("under-budget completion received an additional report resource")
	}

	large := check
	large.ID = tasks.CompletionAssignment(strings.Repeat("a", 64), strings.Repeat("b", 32))
	primaryReport := completionFixtureReport(value.Map{
		"complete": true, "choice": "other", "confident": true, "mode": "auto",
		"summary":               "Selection submitted with its validation check incomplete.",
		"rejected_alternatives": "small", "rejection_reasons": value.Map{"small": "No current evidence closes its missing edge."},
		"evidence": []any{strings.Repeat("Detailed retained source evidence. ", 171)},
	})
	primaryReport["complete"] = false
	checklist := value.List(primaryReport["checklist"])
	for i, item := range checklist {
		if value.Obj(item)["id"] == "validation" {
			checklist[i] = value.Map{"id": "validation", "status": "unfinished", "reason": "Check the assigned profile for deferred validation."}
		}
	}
	large.Inputs = value.Merge(check.Inputs, value.Map{
		"primary_report":     primaryReport,
		"primary_result":     strings.Repeat("c", 64),
		"primary_assignment": value.Merge(value.Obj(check.Inputs["primary_assignment"]), value.Map{"configured_options": small["options"]}),
	})
	before := value.MustDigest(large.Inputs)
	agent, wire, err = worker.Prepare(ctx, large)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := value.Object([]byte(wire[strings.IndexByte(wire, '{'):]))
	if err != nil {
		t.Fatal(err)
	}
	largeInputs := value.Obj(projected["inputs"])
	inline := value.Obj(largeInputs["primary_report"])
	for _, field := range []string{"complete", "choice", "confident", "mode", "checklist", "rejected_alternatives", "rejection_reasons"} {
		if !value.Equal(inline[field], primaryReport[field]) {
			t.Fatalf("selection completion projection lost current field %s", field)
		}
	}
	if inline["evidence"] != nil || value.Obj(value.Obj(largeInputs["primary_assignment"])["configured_options"])["delivery_reference"] != "options" ||
		!value.Equal(largeInputs["requirements"], large.Inputs["requirements"]) ||
		!value.Equal(largeInputs["comparison"], value.Obj(small["inputs"])["comparison"]) ||
		before != value.MustDigest(large.Inputs) {
		t.Fatal("overflow completion lost scoring facts or mutated retained inputs")
	}
	primaryReader := validationTool(t, agent.Tools, "read_assigned_alternatives_report")
	for _, args := range []string{
		`{"report":"unrelated","offset":0}`,
		`{"report":"primary_report","option_id":"other","offset":0}`,
		`{"report":"primary_report","field":"unrelated","offset":0}`,
	} {
		if _, err := primaryReader.Execute(ctx, []byte(args)); err == nil {
			t.Fatalf("completion reader admitted unassigned evidence: %s", args)
		}
	}
	wantPrimary, err := value.Canonical(primaryReport)
	if err != nil {
		t.Fatal(err)
	}
	var copied strings.Builder
	for offset := 0; ; {
		args, _ := value.Canonical(value.Map{"report": "primary_report", "raw": true, "offset": offset})
		raw, err := primaryReader.Execute(ctx, args)
		page := value.Obj(raw)
		if err != nil || page["sha256"] != value.Hash(wantPrimary) || value.Int(page["offset"]) != offset {
			t.Fatalf("recovery page at offset %d with digest %s returned offset %v and digest %v: %v", offset, value.Hash(wantPrimary), page["offset"], page["sha256"], err)
		}
		copied.WriteString(value.String(page["data"]))
		if page["next_offset"] == nil {
			break
		}
		offset = value.Int(page["next_offset"])
	}
	if copied.String() != string(wantPrimary) {
		t.Fatal("overflow recovery changed the full accepted primary report")
	}
	resolution := focused
	resolution.Inputs = value.Merge(focused.Inputs, value.Map{"answer": value.Map{"choice": "other", "user_source": "issue:7"}})
	if worker.ExecutionIdentity(resolution, "test")["development_selection_delivery"] != developmentSelectionDeliveryVersion {
		t.Fatal("sourced resolution inherited automatic selection delivery")
	}

	// Reassemble both complete reports directly through the pager. In a native
	// session the controller still charges every page against cumulative context.
	cfg := agents.AgentConfig{}
	sharedOptions := value.Map{"inputs": request.Inputs, "options": request.Inputs["alternatives_options"]}
	if err := deliverDevelopmentSelection(request, &cfg, sharedOptions, false); err != nil {
		t.Fatal(err)
	}
	if got := value.Obj(value.Obj(sharedOptions["inputs"])["alternatives_options"])["delivery_reference"]; got != "options" ||
		!value.Equal(sharedOptions["options"], request.Inputs["alternatives_options"]) {
		t.Fatal("identical prepared controls were not preserved through their top-level reference")
	}
	reader := validationTool(t, cfg.Tools, "read_assigned_alternatives_report")
	if value.Obj(reader.InputSchema["properties"])["raw"] != nil {
		t.Fatal("selection reader advertised a comparison-only representation")
	}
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

func TestBoundedLaterDevelopmentComparisonDeliversExactScopedRubric(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	assessment := issueAssessment()
	first := value.Obj(value.List(assessment["rubrics"])[0])
	scoped := value.Merge(first, value.Map{"id": "tests", "rationale": "Review the full design against the acceptance tests."})
	assessment["rubrics"] = []any{first, scoped}
	assessment["complete"] = true
	assessment["summary"] = strings.Repeat("Accepted assessment detail. ", 115)
	assessment["findings"] = []any{"The repair requires the recorded failed head."}
	assessment["checklist"] = []any{value.Map{"evidence": strings.Repeat("Already checked. ", 145)}}
	assessment["counterevidence"] = []any{"Combining both source changes would skip the required CI failure."}
	assessment["evidence"] = []any{"issue:7", "fixture-tests"}
	assessment["mandatory_constraints"] = []any{"Publish distinct integer and label changes in order."}

	previous, err := developmentMaterialDesign(value.Map{"solutions": []any{issueSolution("agreed", "smallest", 90)}}, "agreed")
	if err != nil {
		t.Fatal(err)
	}
	requirement := strings.Repeat("Keep both ordered fixture stages and their published checkpoint. ", 50)
	profile := &config.ValidationProfile{
		Version: 1, BroadLocation: "ci",
		Constraints:   []config.ValidationConstraint{{Kind: "no_local_broad", Source: "invocation"}},
		TargetedTests: []config.GoTestSelection{{Path: "answer_test.go", Name: "TestFixtureSmoke"}},
	}
	profileJSON, err := value.Canonical(profile)
	if err != nil {
		t.Fatal(err)
	}
	wantProfile, err := value.Object(profileJSON)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{
		ID: "workflow/issue-alternatives/comparison-1", Role: "reviewer", BehaviorRole: "comparison", originalComparison: true,
		Invocation:        config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"},
		ValidationProfile: profile,
		Inputs: value.Map{
			"target_revision": "pinned-target", "rubric": "tests",
			"requirements":            value.Map{"text": requirement},
			"original_request":        requirement,
			"earlier_selected_design": value.Map{"rubric": "whole", "option_id": "agreed", "design": previous},
		},
		decisionDelivery: &decisionAssignmentDelivery{sources: map[string]decisions.Source{}},
	}
	rows := []any{}
	for i := range 17 {
		rows = append(rows, value.Map{"decision": value.Map{
			"id": fmt.Sprintf("commitment-%d", i), "revision": 1, "status": "provisional",
			"constraint": strings.Repeat("Preserve every selected requirement. ", 35),
			"scope":      value.Map{"statement": "Selected fixture paths."}, "sources": []string{"fixture-proof"},
		}, "applicability": "applicable"})
	}
	request = request.withControllerEvidence("repository_decisions", value.Map{
		"commitments": rows, "proof_source_fingerprint": value.MustDigest(request.decisionDelivery.sources),
	}).withControllerEvidence("assessment", assessment)
	original := value.MustDigest(request.Inputs)
	worker := &SDKWorker{Provider: agents.Claude, Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}

	firstComparison := request
	firstComparison.ID = "workflow/issue-alternatives/comparison-0"
	firstComparison.Inputs = value.Clone(request.Inputs).(value.Map)
	delete(firstComparison.Inputs, "earlier_selected_design")
	codex := &SDKWorker{Provider: agents.Codex, Config: worker.Config}
	if _, _, err := codex.Prepare(ctx, firstComparison); err == nil || !strings.Contains(err.Error(), "fresh-worker target context") {
		t.Fatalf("raw Codex first-comparison wire unexpectedly changed: %v", err)
	}
	if worker.ExecutionIdentity(request, "test")["development_comparison_delivery"] != developmentComparisonDeliveryVersion ||
		worker.ExecutionIdentity(firstComparison, "test")["development_comparison_delivery"] != developmentComparisonDeliveryVersion ||
		codex.ExecutionIdentity(firstComparison, "test")["development_comparison_delivery"] != nil ||
		codex.ExecutionIdentity(firstComparison, "test")["development_comparison_output"] != nil {
		t.Fatal("first comparison delivery escaped its provider scope")
	}
	firstComparison.nativeOutputSchema, err = developmentComparisonOutputSchema(firstComparison)
	if err != nil {
		t.Fatal(err)
	}

	check := request
	check.retainedCompletionCheck = true
	check.Inputs = value.Merge(request.Inputs, value.Map{
		"primary_assignment": value.Map{"request": value.Map{"inputs": request.Inputs}},
		"primary_report":     value.Map{"complete": false, "summary": "Review incomplete."},
	})
	for _, child := range []Request{firstComparison, request, check} {
		agent, wire, err := worker.Prepare(ctx, child)
		if err != nil {
			t.Fatalf("comparison preparation (completion=%t): %v", child.retainedCompletionCheck, err)
		}
		payload, err := value.Object([]byte(wire[strings.IndexByte(wire, '{'):]))
		if err != nil {
			t.Fatal(err)
		}
		if !value.Equal(payload["validation_profile"], wantProfile) {
			t.Fatal("native comparison changed the inline validation profile")
		}
		for _, phrase := range []string{"validation_profile.targeted_tests", "validation_profile.broad_location", "validation_profile.constraints",
			"validation_policy only for unanswered material recipe availability", "validation_receipt only for material execution evidence", "The profile does not establish execution"} {
			if !strings.Contains(agent.Instructions, phrase) {
				t.Errorf("native comparison lacks %q", phrase)
			}
		}
		inputs := value.Obj(payload["inputs"])
		inlined := value.Obj(inputs["assessment"])
		if !value.Equal(inlined["rubrics"], []any{scoped}) ||
			!value.Equal(inlined["mandatory_constraints"], assessment["mandatory_constraints"]) ||
			!value.Equal(inputs["requirements"], request.Inputs["requirements"]) ||
			value.Obj(inputs["original_request"])["delivery_reference"] != "inputs.requirements.text" ||
			!value.Equal(inputs["earlier_selected_design"], child.Inputs["earlier_selected_design"]) ||
			inlined["summary"] != nil || inlined["checklist"] != nil {
			t.Fatal("comparison lost governing inputs or repeated paged assessment prose")
		}
		if child.ID == firstComparison.ID {
			fields := value.Obj(agent.OutputSchema["properties"])
			solution := value.Obj(value.Obj(value.Obj(fields["solutions"])["items"])["properties"])
			if !strings.Contains(value.String(value.Obj(solution["material_doubts"])["description"]), "Only unresolved materially relevant uncertainty") ||
				!strings.Contains(value.String(value.Obj(solution["feasibility_reason"])["description"]), "confirmed conflicts") {
				t.Fatal("first structured comparison did not distinguish infeasibility from material doubt")
			}
		}
		ref := value.Obj(value.Obj(value.Obj(inputs["alternatives_report_delivery"])["reports"])["assessment"])
		want, _ := value.Canonical(assessment["findings"])
		reader := validationTool(t, agent.Tools, "read_assigned_alternatives_report")
		page, err := reader.Execute(ctx, []byte(`{"report":"assessment","field":"findings","offset":0}`))
		if err != nil || value.Obj(page)["data"] != string(want) ||
			value.Obj(page)["report_sha256"] != value.MustDigest(assessment) || ref["sha256"] != value.MustDigest(assessment) {
			t.Fatalf("bounded page did not reconstruct exact assessment evidence: %v", err)
		}
		if _, err := reader.Execute(ctx, []byte(`{"report":"comparison","offset":0}`)); err == nil {
			t.Fatal("later comparison could read a report outside its assignment")
		}
		if _, err := reader.Execute(ctx, []byte(`{"report":"assessment","field":"findings","raw":true,"offset":0}`)); err == nil {
			t.Fatal("comparison accepted ambiguous full and field selectors")
		}
		if child.retainedCompletionCheck {
			originalInputs := value.Obj(value.Obj(value.Obj(inputs["primary_assignment"])["request"])["inputs"])
			for _, field := range []string{"assessment", "earlier_selected_design", "requirements"} {
				if value.Obj(originalInputs[field])["delivery_reference"] != "inputs."+field {
					t.Fatalf("retained completion duplicated or lost %s", field)
				}
			}
		}
	}
	paged := request
	paged.comparisonPart, paged.pageEarlierDesign = comparisonOptionsPart, true
	paged = paged.withControllerEvidence("earlier_selected_design", request.Inputs["earlier_selected_design"])
	if worker.ExecutionIdentity(paged, "test")["earlier_design_delivery"] != earlierDesignDeliveryVersion ||
		worker.ExecutionIdentity(firstComparison, "test")["earlier_design_delivery"] != nil {
		t.Fatal("earlier design delivery escaped the captured later comparison")
	}
	changed := paged
	changed.Inputs = value.Merge(paged.Inputs, value.Map{"earlier_selected_design": value.Map{
		"rubric": "whole", "option_id": "agreed", "design": value.Map{"approach": "replace the trusted design"},
	}})
	if _, _, err := worker.Prepare(ctx, changed); err == nil || !strings.Contains(err.Error(), "exact controller-captured earlier design") {
		t.Fatalf("altered earlier design reached delivery: %v", err)
	}
	readAssessment := func(full bool, expected value.Map) {
		t.Helper()
		// Each case starts with the same fresh-worker and total budget.
		agent, _, err := worker.Prepare(ctx, firstComparison)
		if err != nil {
			t.Fatal(err)
		}
		reader := validationTool(t, agent.Tools, "read_assigned_alternatives_report")
		want, err := value.Canonical(expected)
		if err != nil {
			t.Fatal(err)
		}
		var collected strings.Builder
		for offset := 0; ; {
			args := value.Map{"report": "assessment", "offset": offset}
			if full {
				args["raw"] = true
			}
			raw, _ := value.Canonical(args)
			page, err := reader.Execute(ctx, raw)
			wire, _ := json.Marshal(page)
			row := value.Obj(page)
			if err != nil || len(wire) > decisions.PageBytes || row["sha256"] != value.Hash(want) ||
				value.Int(row["offset"]) != offset || value.Int(row["total_bytes"]) != len(want) {
				t.Fatalf("assessment page has the wrong bytes, hash or limits: %v", err)
			}
			if !full && (row["representation"] != "omitted" || row["report_sha256"] != value.MustDigest(assessment)) {
				t.Fatal("omitted values were not joined to the full original assessment")
			}
			collected.WriteString(value.String(row["data"]))
			if row["next_offset"] == nil {
				break
			}
			next := value.Int(row["next_offset"])
			if next <= offset || next != collected.Len() {
				t.Fatal("assessment page did not advance")
			}
			offset = next
		}
		if collected.String() != string(want) {
			t.Fatal("assignment reader changed assessment values")
		}
	}
	readAssessment(false, value.Map{
		"rubrics": []any{first}, "complete": assessment["complete"], "summary": assessment["summary"],
		"findings": assessment["findings"], "checklist": assessment["checklist"], "counterevidence": assessment["counterevidence"],
	})
	readAssessment(true, assessment)
	if value.MustDigest(request.Inputs) != original {
		t.Fatal("comparison delivery changed the durable request")
	}
	altered := request
	altered.Inputs = value.Merge(request.Inputs, value.Map{"assessment": value.Map{"scope": "Modified after capture"}})
	if _, _, err := worker.Prepare(ctx, altered); err == nil || !strings.Contains(err.Error(), "exact controller-captured assessment") {
		t.Fatalf("altered assessment reached native delivery: %v", err)
	}
}
