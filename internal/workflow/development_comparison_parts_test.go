package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func strictComparisonSchema(schema value.Map) bool {
	for _, variant := range value.List(value.Clone(schema["anyOf"])) {
		if !strictComparisonSchema(value.Obj(variant)) {
			return false
		}
	}
	if schema["type"] == "object" {
		properties := value.Obj(schema["properties"])
		required := map[string]bool{}
		for _, raw := range value.List(value.Clone(schema["required"])) {
			required[value.String(raw)] = true
		}
		if schema["additionalProperties"] != false || len(required) != len(properties) {
			return false
		}
		for key, raw := range properties {
			if !required[key] || !strictComparisonSchema(value.Obj(raw)) {
				return false
			}
		}
	}
	return schema["type"] != "array" || strictComparisonSchema(value.Obj(schema["items"]))
}

func TestManagedComparisonPartsReuseAcceptedOptionsAfterEvidenceFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		provider agents.Provider
		model    string
		failure  string
	}{
		{agents.Codex, "gpt-fixture", "binding"},
		{agents.Claude, "claude-fixture", "raw-cap"},
		{agents.Claude, "claude-fixture", "structured-cap"},
	} {
		t.Run(tc.failure, func(t *testing.T) {
			t.Parallel()
			x, _ := newScopedDevelopmentReportFixture(t)
			f := x.f
			f.nativeModel = tc.model
			fail := true
			f.nativeCall = func(ctx context.Context, id string, request agents.Request) error {
				if !strings.Contains(id, "/issue-alternatives/comparison-") {
					return nil
				}
				if request.Agent.Provider != tc.provider || !strictComparisonSchema(request.Agent.OutputSchema) {
					return errors.New("comparison did not receive its closed native schema")
				}
				check := value.Obj(value.Obj(request.Agent.OutputSchema["properties"])["checklist"])
				compact := value.Obj(check["items"])["anyOf"] != nil
				if compact != (tc.provider == agents.Claude && strings.HasSuffix(id, "/comparison-0")) {
					return errors.New("compact checklist leaked outside the native Claude option phase")
				}
				if compact {
					variants := value.List(value.Clone(value.Obj(check["items"])["anyOf"]))
					if value.Obj(value.Obj(variants[0])["properties"])["reason"] != nil ||
						value.Obj(value.Obj(variants[1])["properties"])["reason"] == nil {
						return errors.New("reference subset schema did not retain a reason only for unfinished work")
					}
				}
				decisions := validationTool(t, request.Agent.Tools, "read_assigned_decision")
				raw, err := decisions.Execute(ctx, []byte(`{"kind":"decision","id":"decision-00","offset":0}`))
				if err != nil || (value.Obj(raw)["representation"] == "decision_rationale") != (tc.provider == agents.Codex) {
					return fmt.Errorf("wrong comparison decision view: %v", err)
				}
				if strings.HasSuffix(id, "/comparison-evidence-0") {
					for _, tool := range request.Agent.Tools {
						switch tool.Name {
						case "write_file", "run_validation", "refresh_validation", "validation_receipt":
							return errors.New("evidence reviewer received an execution tool")
						}
					}
					reader := validationTool(t, request.Agent.Tools, "read_assigned_alternatives_report")
					view, err := reader.Execute(ctx, []byte(`{"report":"comparison_options","offset":0}`))
					focused := value.Obj(view)
					if err != nil || focused["representation"] != "option_evidence" || focused["next_offset"] != nil {
						return fmt.Errorf("missing bounded evidence for both options: %v", err)
					}
					fields, err := value.Object([]byte(value.String(focused["data"])))
					options := value.List(fields["solutions"])
					if err != nil || len(options) != 2 {
						return fmt.Errorf("evidence reviewer lost exact option ratings evidence: %v", err)
					}
					for i, source := range []value.Map{issueSolution("a", "alternative", 90), issueSolution("b", "smallest", 60)} {
						for _, name := range []string{"id", "rating_evidence", "evidence", "handled_edges", "unhandled_edges"} {
							if !value.Equal(value.Obj(options[i])[name], source[name]) {
								return fmt.Errorf("focused evidence changed option %d %s", i, name)
							}
						}
					}
					page, err := reader.Execute(ctx, []byte(`{"report":"comparison_options","option_id":"a","field":"recommendation_reason","offset":0}`))
					want := issueSolution("a", "alternative", 90)["recommendation_reason"]
					data, _ := value.Canonical(want)
					if err != nil || value.Obj(page)["data"] != string(data) {
						return fmt.Errorf("evidence reviewer lost the exact option page: %v", err)
					}
				}
				return nil
			}
			f.nativeResponse = func(id string, request agents.Request, raw []byte) (agents.Response, error) {
				response := agents.Response{Text: string(raw)}
				if request.Agent.OutputSchema == nil {
					return response, nil
				}
				report, err := value.Object(raw)
				if err != nil {
					return response, err
				}
				if report["summary"] == nil && strings.HasSuffix(id, "/implementation") {
					report["summary"] = "Completed the assigned initial implementation."
				}
				if id == f.id+"/issue-alternatives/assessment" {
					response.Text = "Completed the review. The native report follows.\n"
				}
				if fail && strings.HasSuffix(id, "/comparison-evidence-0") {
					switch tc.failure {
					case "binding":
						report["options_binding_sha256"] = strings.Repeat("a", 64)
					case "raw-cap":
						response.Text = strings.Repeat("x", 8193)
					case "structured-cap":
						report["summary"] = strings.Repeat("x", 8193)
					}
				}
				response.Structured, err = value.Canonical(report)
				return response, err
			}
			first, err := f.run(nil)
			assessment := f.id + "/issue-alternatives/assessment"
			analysis := f.id + "/issue-alternatives/comparison-0"
			verification := f.id + "/issue-alternatives/comparison-evidence-0"
			if err != nil || f.calls[analysis] != 1 || f.calls[verification] != 1 || x.creates != 0 {
				t.Fatalf("first evidence failure did not stop before publication: %s, %v, %v", first["error"], f.calls, err)
			}
			wantFailure := "output exceeds reserved 8 KB"
			if tc.failure == "binding" {
				wantFailure = "invalid structured output"
			}
			if !strings.Contains(value.String(first["error"]), wantFailure) {
				t.Fatalf("expected %q, got %v", wantFailure, first["error"])
			}
			fail = false
			final, err := f.run(&tasks.Continuation{Retry: true})
			if err != nil || f.calls[assessment] != 1 || f.calls[analysis] != 1 || f.calls[verification] != 2 || x.creates != 1 {
				t.Fatalf("retry did not reuse the complete analysis: %s, %v, %v", final["error"], f.calls, err)
			}
			store, err := tasks.NewRepository(f.loc, f.last.developmentRepository(), f.last.Directory)
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{analysis, verification} {
				found := false
				for _, raw := range value.Obj(manifest["entries"]) {
					components := value.Obj(value.Obj(raw)["components"])
					if value.Obj(components["task"])["id"] != id {
						continue
					}
					found = true
					saved, err := store.CapturedAssignment(tasks.Capture{Components: components})
					pin := value.Obj(saved["execution"])["development_comparison_criteria_delivery"]
					wantPin := id == analysis && tc.provider == agents.Claude
					if err != nil || (pin != nil) != wantPin || wantPin && !value.Equal(pin, comparisonCriteriaDeliveryVersion) {
						t.Fatalf("wrong option delivery pin in retained capture (want pin %t): %v", wantPin, err)
					}
					focusedPin := value.Obj(saved["execution"])["development_comparison_decision_read"]
					wantFocused := tc.provider == agents.Codex
					if (focusedPin != nil) != wantFocused || wantFocused && !value.Equal(focusedPin, comparisonDecisionReadVersion) {
						t.Fatal("wrong decision-read pin in retained capture")
					}
				}
				if !found {
					t.Fatalf("missing exact comparison capture for %s", id)
				}
			}
			proof, err := f.last.developmentProof(context.Background())
			if err != nil || !value.Equal(proof["version"], comparisonPartsVersion) {
				t.Fatalf("missing versioned comparison proof: %v", err)
			}
			if (proof["comparison_checklist"] == comparisonChecklistSubset) != (tc.provider == agents.Claude) {
				t.Fatal("retained proof lost its option checklist format")
			}
			ctx := context.Background()
			assessmentRef := value.Obj(value.Obj(proof["stages"])["assessment"])
			raw, err := f.last.Engine.Lifecycle.Outcome(value.Map{"result": assessmentRef["result"]})
			if err != nil {
				t.Fatal(err)
			}
			var accepted Outcome
			if err := decodeOutcome(raw, &accepted); err != nil {
				t.Fatal(err)
			}
			receipt, err := tasks.ValidateNativeReceipt(ctx, f.loc, assessment, accepted.NativeEvidence)
			if err != nil {
				t.Fatal(err)
			}
			actual := value.Obj(value.List(accepted.Report["rubrics"])[0])
			if tc.provider == agents.Claude {
				if proof["assessment_output_contract"] != tasks.StructuredDevelopmentAssessmentVersion ||
					accepted.NativeEvidence["output_contract"] != tasks.StructuredDevelopmentAssessmentVersion ||
					!value.Equal(receipt["structured"], accepted.Report) || actual["criteria"] == nil || actual["weights"] != nil ||
					!strings.HasPrefix(value.String(receipt["text"]), "Completed the review.") {
					t.Fatal("resumed Claude assessment lost its exact wire report or original native text")
				}
			} else if proof["assessment_output_contract"] != nil || receipt["structured"] != nil || actual["criteria"] != nil || actual["weights"] == nil {
				t.Fatal("Codex assessment changed from the original raw rubric maps")
			}
			inputs := value.Obj(f.observed[verification]["inputs"])
			binding := value.Obj(inputs["options_binding"])
			if binding["assessment_sha256"] != value.MustDigest(accepted.Report) || binding["assessment_sha256"] != assessmentRef["report"] {
				t.Fatal("comparison evidence must bind the exact immutable assessment")
			}
			if tc.provider == agents.Claude {
				projected, err := claimedDevelopmentAssessment(accepted, proof["assessment_output_contract"])
				if err != nil || binding["assessment_projection_sha256"] != value.MustDigest(projected) ||
					binding["assessment_projection_sha256"] == binding["assessment_sha256"] {
					t.Fatalf("comparison evidence did not bind the distinct Go rubric projection: %v", err)
				}
			} else if binding["assessment_projection_sha256"] != nil {
				t.Fatal("legacy comparison evidence added a projection binding")
			}
			combined, err := f.last.developmentComparison(proof, "whole")
			if err != nil || len(value.List(combined["solutions"])) != 2 || len(value.List(combined["evidence"])) != 2 {
				t.Fatalf("the recovered exact proof lost material evidence: %v", err)
			}
		})
	}
}

func TestManagedSplitSelectionRetryKeepsBothAcceptedComparisonReceipts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	x, _ := newScopedDevelopmentReportFixture(t)
	f := x.f
	const selectionSuffix = "/issue-alternatives/selection-0"
	reject := true
	var comparisonHash string
	f.nativeCall = func(ctx context.Context, id string, request agents.Request) error {
		if !strings.HasSuffix(id, selectionSuffix) {
			return nil
		}
		payload, err := value.Object([]byte(request.Prompt[strings.IndexByte(request.Prompt, '{'):]))
		if err != nil {
			return err
		}
		inputs := value.Obj(payload["inputs"])
		delivery := value.Obj(inputs["alternatives_report_delivery"])
		if !value.Equal(delivery["version"], splitComparisonSelectionDeliveryVersion) {
			return errors.New("managed split comparison did not deliver focused automatic selection")
		}
		references := value.Obj(delivery["reports"])
		hash := value.String(value.Obj(references["comparison"])["sha256"])
		if comparisonHash != "" && comparisonHash != hash {
			return errors.New("retry used a different comparison")
		}
		comparisonHash = hash
		reader := validationTool(t, request.Agent.Tools, "read_assigned_alternatives_report")
		raw, err := reader.Execute(ctx, []byte(`{"report":"comparison","offset":0}`))
		if err != nil || value.Obj(raw)["report_sha256"] != comparisonHash || value.Obj(raw)["representation"] != "selection_evidence" {
			return fmt.Errorf("selector could not read its exact comparison evidence: %v", err)
		}
		decisions := validationTool(t, request.Agent.Tools, "read_assigned_decision")
		excerpt, err := decisions.Execute(ctx, []byte(`{"kind":"decision","id":"decision-00","offset":0}`))
		if err != nil || value.Obj(excerpt)["representation"] != "decision_rationale" {
			return fmt.Errorf("selector did not receive the focused decision default: %v", err)
		}
		full, err := decisions.Execute(ctx, []byte(`{"kind":"decision","id":"decision-00","offset":0,"raw":true}`))
		page := value.Obj(full)
		if err != nil || page["sha256"] != value.Obj(excerpt)["record_sha256"] ||
			page["sha256"] != value.Hash([]byte(value.String(page["data"]))) {
			return fmt.Errorf("selector lost access to the exact captured decision: %v", err)
		}
		proof, err := decisions.Execute(ctx, []byte(`{"kind":"proof","id":"fixture-proof","offset":0}`))
		if err != nil || value.Obj(proof)["data"] != "Zml4dHVyZSBiZWhhdmlvcg==" {
			return fmt.Errorf("selector lost access to its exact captured source: %v", err)
		}
		if _, err := decisions.Execute(ctx, []byte(`{"kind":"decision","id":"decision-11","offset":0}`)); err == nil {
			return errors.New("selector received a decision outside its source scope")
		}
		return nil
	}
	f.semanticReport = func(id string, report value.Map) value.Map {
		if reject && strings.HasSuffix(id, selectionSuffix) {
			report["choice"] = "b"
		}
		return report
	}
	first, err := f.run(nil)
	selection := f.id + selectionSuffix
	options := f.id + "/issue-alternatives/comparison-0"
	evidence := f.id + "/issue-alternatives/comparison-evidence-0"
	if err != nil || !strings.Contains(value.String(first["error"]), "selection disagrees with Go scoring") ||
		f.calls[options] != 1 || f.calls[evidence] != 1 || f.calls[selection] != 1 || x.creates != 0 {
		t.Fatalf("inconsistent selector should block after both accepted proofs: %s, %v, %v", first["error"], f.calls, err)
	}
	retained := func() value.Map {
		t.Helper()
		refs := value.Map{}
		err := f.last.Engine.Lifecycle.InspectPolicies(ctx, func(control value.Map) error {
			rows := value.Obj(control["tasks"])
			for _, id := range []string{options, evidence} {
				task := value.Obj(rows[id])
				if task["state"] != "succeeded" || task["native_result"] == nil {
					return fmt.Errorf("missing accepted native result for %s", id)
				}
				refs[id] = value.Clone(task["native_result"])
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return refs
	}
	before := retained()
	reject = false
	final, err := f.run(&tasks.Continuation{Retry: true})
	if err != nil || f.calls[options] != 1 || f.calls[evidence] != 1 || f.calls[selection] != 2 || x.creates != 1 ||
		!value.Equal(retained(), before) {
		t.Fatalf("selector retry replayed or changed a prior proof: %s, %v, %v", final["error"], f.calls, err)
	}
	proof, err := f.last.developmentProof(ctx)
	if err != nil {
		t.Fatal(err)
	}
	combined, err := f.last.developmentComparison(proof, "whole")
	if err != nil || value.MustDigest(combined) != comparisonHash || value.Obj(proof["choices"])["whole"] != "a" {
		t.Fatalf("accepted selection left different historical comparison data: %v", err)
	}
}

func TestComparisonEvidencePagerPreservesExactFullOptions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	analysis := value.Map{
		"complete": true, "rubric": "whole", "target_revision": "fixture-requirement",
		"summary": strings.Repeat("Prior comparison detail. ", 160), "findings": []any{"Material counterevidence."},
		"solutions": []any{issueSolution("a", "smallest", 90), issueSolution("b", "alternative", 60)},
	}
	assessment := issueAssessment()
	assessment["evidence"] = []any{"original issue requirements"}
	request := Request{
		ID: "fixture/issue-alternatives/comparison-evidence-0", Role: "reviewer", BehaviorRole: "comparison",
		Invocation:         config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"},
		originalComparison: true, comparisonPart: comparisonEvidencePart,
		Inputs: value.Map{"rubric": "whole", "target_revision": analysis["target_revision"], "alternatives_options": value.Map{"test": "fixture"}},
	}
	original := Outcome{ID: "fixture/issue-alternatives/comparison-0", Report: analysis}
	original.NativeEvidence = value.Map{"assignment": original.ID, "output_contract": tasks.StructuredComparisonPartVersion,
		"original_sha256": value.MustDigest(analysis), "hash": value.Hash([]byte("original options receipt"))}
	binding, err := comparisonEvidenceBinding(original, assessment, assessment, value.MustDigest(request.Inputs["alternatives_options"]))
	if err != nil {
		t.Fatal(err)
	}
	request = request.withControllerEvidence("assessment", assessment).
		withControllerEvidence("comparison_options", analysis).
		withControllerEvidence("options_binding", binding)
	request.Inputs["options_binding_sha256"] = value.MustDigest(binding)
	captured := value.MustDigest(request.Inputs)
	var cfg agents.AgentConfig
	payload := value.Map{"inputs": request.Inputs}
	if err := deliverDevelopmentComparison(request, &cfg, payload); err != nil {
		t.Fatal(err)
	}
	if captured != value.MustDigest(request.Inputs) {
		t.Fatal("delivery changed retained assignment")
	}
	worker := &SDKWorker{Provider: agents.Claude}
	if worker.ExecutionIdentity(request, "fixture")["development_comparison_evidence_delivery"] != developmentComparisonEvidenceDeliveryVersion {
		t.Fatal("evidence projection was absent from execution identity")
	}
	reader := validationTool(t, cfg.Tools, "read_assigned_alternatives_report")
	var joined strings.Builder
	for offset := 0; ; {
		args, _ := value.Canonical(value.Map{"report": "comparison_options", "raw": true, "offset": offset})
		raw, err := reader.Execute(ctx, args)
		page := value.Obj(raw)
		if err != nil || page["sha256"] != value.MustDigest(analysis) || !value.Equal(page["offset"], offset) {
			t.Fatalf("changed exact report page at %d: %v", offset, err)
		}
		joined.WriteString(value.String(page["data"]))
		if page["next_offset"] == nil {
			break
		}
		offset = value.Int(page["next_offset"])
	}
	want, _ := value.Canonical(analysis)
	if joined.String() != string(want) {
		t.Fatal("raw paging lost exact original report bytes")
	}
	for _, args := range []string{
		`{"report":"comparison_options","option_id":"other","field":"rating_evidence","offset":0}`,
		`{"report":"comparison_options","option_id":"a","raw":true,"offset":0}`,
		`{"report":"comparison_options","field":"foreign","offset":0}`,
		`{"report":"comparison_options","offset":8192}`,
	} {
		if _, err := reader.Execute(ctx, []byte(args)); err == nil {
			t.Errorf("accepted foreign proof read %s", args)
		}
	}
}

func TestComparisonEvidenceReadsOnlyPlannedValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestFixtureSmoke"}
	r, request := nativeValidationFixture(t, "ci", map[string]string{"answer_test.go": `package fixture
import "testing"
func TestFixtureSmoke(t *testing.T) {}
`}, selected)
	request.Role, request.BehaviorRole = "reviewer", "comparison"
	request.Invocation.Skill = "dk-workflows:dk-issue-alternatives"
	request.originalComparison, request.comparisonPart = true, comparisonEvidencePart
	tools, err := r.RepositoryToolsContext(ctx, false, request)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		switch tool.Name {
		case "validation_receipt", "refresh_validation", "run_validation":
			t.Fatalf("pre-implementation evidence review received %s", tool.Name)
		}
	}
	policy, err := validationTool(t, tools, "validation_policy").Execute(ctx, []byte(`{}`))
	if err != nil || !value.Equal(value.Obj(policy)["profile"], request.ValidationProfile) {
		t.Fatalf("evidence review lost the pinned planned validation: %v", err)
	}
	request.comparisonPart = comparisonOptionsPart
	tools, err = r.RepositoryToolsContext(ctx, false, request)
	if err != nil {
		t.Fatal(err)
	}
	validationTool(t, tools, "validation_receipt")
	validationTool(t, tools, "refresh_validation")
}

func TestDevelopmentComparisonPartsRejectChangedEvidence(t *testing.T) {
	t.Parallel()
	const target, rubric = "fixture-requirement", "whole"
	assessment := issueAssessment()
	assessment["evidence"] = []any{"original requirements"}
	settings := value.MustDigest(value.Map{"selection": "automatic"})
	proof := value.Map{"version": comparisonPartsVersion, "requirements": target, "comparison_settings_sha256": settings}
	analysis := Outcome{ID: "fixture/issue-alternatives/comparison-0", Report: value.Map{
		"complete": true, "rubric": rubric, "target_revision": target, "alternative_coverage": "Examined both distinct designs.",
		"evidence": []any{"option evidence"}, "findings": []any{"option finding"},
		"solutions": []any{issueSolution("a", "smallest", 90), issueSolution("b", "alternative", 60)},
	}}
	analysis.NativeEvidence = value.Map{"assignment": analysis.ID, "output_contract": tasks.StructuredComparisonPartVersion,
		"original_sha256": value.MustDigest(analysis.Report), "hash": value.Hash([]byte("fixture option receipt"))}
	binding, err := comparisonEvidenceBinding(analysis, assessment, assessment, settings)
	if err != nil {
		t.Fatal(err)
	}
	verification := Outcome{Report: value.Map{"complete": true, "rubric": rubric, "target_revision": target,
		"options_binding_sha256": value.MustDigest(binding), "evidence": []any{"different verification evidence"}, "findings": []any{"verification finding"}}}
	verification.NativeEvidence = value.Map{"output_contract": tasks.StructuredComparisonPartVersion, "original_sha256": value.MustDigest(verification.Report)}
	combined, err := scopedDevelopmentComparison(proof, Outcome{Report: assessment}, rubric, analysis, verification)
	if err != nil || !value.Equal(combined["findings"], []any{"option finding", "verification finding"}) {
		t.Fatalf("proof composition did not preserve material findings: %v", err)
	}
	for _, change := range []struct {
		key   string
		value any
	}{
		{"solutions", analysis.Report["solutions"]}, {"alternative_coverage", "overwritten"},
		{"complete", false}, {"target_revision", "other"}, {"rubric", "different"}, {"options_binding_sha256", strings.Repeat("1", 64)},
	} {
		changed := verification
		changed.Report = value.Merge(verification.Report, value.Map{change.key: change.value})
		changed.NativeEvidence = value.Merge(changed.NativeEvidence, value.Map{"original_sha256": value.MustDigest(changed.Report)})
		if _, err := scopedDevelopmentComparison(proof, Outcome{Report: assessment}, rubric, analysis, changed); err == nil {
			t.Errorf("accepted changed verification field %s", change.key)
		}
	}
	if _, err := scopedDevelopmentComparison(value.Merge(proof, value.Map{"comparison_settings_sha256": strings.Repeat("b", 64)}), Outcome{Report: assessment}, rubric, analysis, verification); err == nil {
		t.Fatal("accepted changed settings under the original verification digest")
	}
	if _, err := scopedDevelopmentComparison(proof, Outcome{Report: assessment}, rubric, analysis, Outcome{}); err == nil {
		t.Fatal("accepted missing evidence phase")
	}
	if _, err := scopedDevelopmentComparison(value.Merge(proof, value.Map{"version": 1}), Outcome{Report: assessment}, rubric, analysis, Outcome{}); err != nil {
		t.Fatalf("legacy proof no longer accepts its exact single report: %v", err)
	}
}

func TestDevelopmentComparisonProtocolKeepsLegacyAssessment(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		name                              string
		provider                          agents.Provider
		new, retainedSplit, retainedTyped bool
		retainedChecklist                 string
		retainedDecisionRead              int
	}{
		{name: "fresh", new: true}, {name: "legacy-single"}, {name: "retained-split", retainedSplit: true},
		{name: "retained-compact-v1", retainedSplit: true, retainedChecklist: comparisonChecklistSingle},
		{name: "retained-structured-assessment", retainedSplit: true, retainedTyped: true, retainedChecklist: comparisonChecklistSubset},
		{name: "fresh-codex", provider: agents.Codex, new: true},
		{name: "retained-split-codex", provider: agents.Codex, retainedSplit: true},
		{name: "retained-evidence-only-codex", provider: agents.Codex, retainedSplit: true, retainedDecisionRead: comparisonDecisionReadVersion},
		{name: "retained-options-codex", provider: agents.Codex, retainedSplit: true, retainedDecisionRead: comparisonOptionDecisionReadVersion},
		{name: "retained-selection-codex", provider: agents.Codex, retainedSplit: true, retainedDecisionRead: comparisonSelectionDecisionReadVersion},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newNativeContinuationFixture(t)
			w := f.worker()
			w.Provider, w.Model = agents.Claude, "claude-fixture"
			if fixture.provider == agents.Codex {
				w.Provider, w.Model = agents.Codex, "gpt-fixture"
			}
			r := Runtime{Engine: &Engine{Worker: &ManagedWorker{Worker: w}, Config: f.loader, Lifecycle: f.control}, Repository: w.Repository}
			request := Request{ID: f.id}
			if err := f.control.Admit(ctx, value.Hash([]byte("fixture workflow"))); err != nil {
				t.Fatal(err)
			}
			if fixture.new {
				if v, err := r.developmentProofVersion(ctx, request, nil); err != nil || v != comparisonPartsVersion {
					t.Fatalf("fresh protocol pin: %d, %v", v, err)
				}
			}
			if fixture.retainedSplit {
				if err := f.control.PolicyControl(ctx, func(values value.Map) error {
					values["go_development_comparison_protocol"] = comparisonPartsVersion
					if fixture.retainedChecklist != "" {
						values[comparisonChecklistControl] = fixture.retainedChecklist
					}
					if fixture.retainedTyped {
						values[developmentAssessmentControl] = tasks.StructuredDevelopmentAssessmentVersion
					}
					if fixture.retainedDecisionRead != 0 {
						values[comparisonDecisionReadControl] = fixture.retainedDecisionRead
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.control.Begin(ctx, f.id+"/issue-alternatives/assessment", value.Hash([]byte("fixture assessment")), true, 1); err != nil {
				t.Fatal(err)
			}
			want := 1
			if fixture.new || fixture.retainedSplit {
				want = comparisonPartsVersion
			}
			if v, err := r.developmentProofVersion(ctx, request, nil); err != nil || v != want {
				t.Fatalf("assessment checkpoint was assigned a different comparison protocol: %d, %v", v, err)
			}
			if enabled, err := r.earlierDesignDelivery(ctx, want); err != nil || enabled != fixture.new {
				t.Fatalf("reopened assessment changed its earlier design delivery: %v, %v", enabled, err)
			}
			if err := f.control.InspectPolicies(ctx, func(values value.Map) error {
				want := fixture.retainedChecklist
				newClaude := fixture.new && w.Provider == agents.Claude
				if newClaude {
					want = comparisonChecklistSubset
				}
				pin, hasPin := values[comparisonDecisionReadControl]
				wantRead := fixture.retainedDecisionRead
				if fixture.new && w.Provider == agents.Codex {
					wantRead = comparisonSelectionDecisionReadVersion
				}
				if hasPin != (wantRead != 0) || hasPin && !value.Equal(pin, wantRead) {
					return errors.New("reopened assignment changed its comparison decision read")
				}
				leaf := Request{Role: "reviewer", BehaviorRole: "comparison", originalComparison: true,
					Invocation:       config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"},
					decisionDelivery: &decisionAssignmentDelivery{}, focusedDecisionRead: value.Int(pin)}
				for _, phase := range []string{comparisonOptionsPart, comparisonEvidencePart} {
					leaf.comparisonPart = phase
					wantFocused := wantRead == comparisonSelectionDecisionReadVersion || wantRead == comparisonOptionDecisionReadVersion ||
						wantRead == comparisonDecisionReadVersion && phase == comparisonEvidencePart
					if got := w.ExecutionIdentity(leaf, "fixture")["development_comparison_decision_read"]; (got != nil) != wantFocused ||
						wantFocused && !value.Equal(got, comparisonDecisionReadVersion) {
						return errors.New("comparison read pin changed the wrong leaf identity")
					}
				}
				leaf.BehaviorRole = "selection"
				leaf.splitComparisonSelection = true
				wantSelection := wantRead == comparisonSelectionDecisionReadVersion
				identity := w.ExecutionIdentity(leaf, "fixture")
				if got := identity["development_selection_decision_read"]; (got != nil) != wantSelection ||
					wantSelection && !value.Equal(got, comparisonSelectionDecisionReadVersion) ||
					identity["development_comparison_decision_read"] != nil {
					return errors.New("wrong automatic decision-reader selection identity")
				}
				leaf.retainedCompletionCheck = true
				if got := w.ExecutionIdentity(leaf, "fixture")["development_selection_decision_read"]; !value.Equal(got, identity["development_selection_decision_read"]) {
					return errors.New("retained completion changed its selection decision reader")
				}
				leaf.Inputs = value.Map{"answer": value.Map{"user_source": "issue:7"}}
				if w.ExecutionIdentity(leaf, "fixture")["development_selection_decision_read"] != nil {
					return errors.New("sourced resolution inherited the automatic decision reader")
				}
				if value.String(values[comparisonChecklistControl]) != want {
					return errors.New("reopened assignment changed its option checklist format")
				}
				if (values[developmentAssessmentControl] == tasks.StructuredDevelopmentAssessmentVersion) != (newClaude || fixture.retainedTyped) {
					return errors.New("reopened assignment changed its assessment output contract")
				}
				if value.Equal(values[developmentAssessmentPromptControl], developmentAssessmentCompactPrompt) != newClaude {
					return errors.New("reopened assignment changed its assessment prompt")
				}
				if _, present := values[comparisonCriteriaDeliveryControl]; present != newClaude ||
					present && !value.Equal(values[comparisonCriteriaDeliveryControl], comparisonCriteriaDeliveryVersion) {
					return errors.New("reopened assignment changed its comparison criteria delivery")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if guidance, err := r.publishedReviewGuidance(ctx); err != nil ||
				(guidance == publishedReviewCurrentBlockersVersion) != fixture.new {
				t.Fatalf("reopened assessment changed its published review guidance: %q, %v", guidance, err)
			}
		})
	}
}

func TestCompactComparisonChecklistRejectsUnboundEvidence(t *testing.T) {
	t.Parallel()
	report := value.Map{
		"complete": true, "summary": "Compared the recorded options.",
		"alternative_coverage": "Two whole-problem approaches.",
		"solutions":            []any{issueSolution("a", "alternative", 90), issueSolution("b", "smallest", 60)},
		"evidence":             []any{"Test scope from the assigned validation profile."},
		"findings":             []any{"Novel counterevidence belongs in the report."},
		"checklist": []any{
			value.Map{"id": "scope", "status": "completed", "evidence": []any{"alternative_coverage"}, "reason": ""},
			value.Map{"id": "evidence", "status": "completed", "evidence": []any{"findings"}, "reason": ""},
			value.Map{"id": "validation", "status": "completed", "evidence": []any{"evidence"}, "reason": ""},
			value.Map{"id": "deliverables", "status": "completed", "evidence": []any{"solutions"}, "reason": ""},
		},
	}
	digest := value.MustDigest(report)
	if err := validateComparisonChecklistReferences(report, comparisonChecklistSingle); err != nil || value.MustDigest(report) != digest {
		t.Fatalf("complete comparison proof was changed or rejected: %v", err)
	}
	subset := value.Clone(report).(value.Map)
	for _, raw := range value.List(subset["checklist"]) {
		item := value.Obj(raw)
		delete(item, "reason")
		item["evidence"] = comparisonChecklistReferences[value.String(item["id"])]
	}
	subset = value.Clone(subset).(value.Map)
	subsetDigest := value.MustDigest(subset)
	if err := validateComparisonChecklistReferences(subset, comparisonChecklistSubset); err != nil || value.MustDigest(subset) != subsetDigest {
		t.Fatalf("distinct reference set was changed or rejected: %v", err)
	}
	if err := validateComparisonChecklistReferences(subset, comparisonChecklistSingle); err == nil {
		t.Fatal("reference sets retroactively changed v1 acceptance")
	}
	for _, tc := range []struct {
		name  string
		alter func(value.Map, value.Map)
	}{
		{"missing reference", func(_ value.Map, row value.Map) { delete(row, "evidence") }},
		{"dangling reference", func(report, _ value.Map) { report["evidence"] = []any{} }},
		{"prose instead of reference", func(_ value.Map, row value.Map) { row["evidence"] = []any{"The tests ran."} }},
		{"unchecked reference", func(_ value.Map, row value.Map) { row["evidence"] = []any{"alternative_coverage"} }},
		{"multiple references", func(_ value.Map, row value.Map) { row["evidence"] = []any{"evidence", "solutions"} }},
		{"completed reason", func(_ value.Map, row value.Map) { row["reason"] = "Repeated proof." }},
		{"false completion", func(_ value.Map, row value.Map) {
			row["status"], row["reason"] = "unfinished", "Source evidence is missing."
		}},
		{"missing checklist item", func(report, _ value.Map) { report["checklist"] = value.List(report["checklist"])[:3] }},
		{"unknown version", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			changed := value.Clone(report).(value.Map)
			if tc.alter == nil {
				proof := value.Map{"version": comparisonPartsVersion, "comparison_settings_sha256": strings.Repeat("b", 64), "comparison_checklist": "unknown"}
				if validDevelopmentProofVersion(proof) {
					t.Fatal("unknown comparison proof checklist format was accepted")
				}
				return
			}
			tc.alter(changed, value.Obj(value.List(changed["checklist"])[2]))
			if err := validateComparisonChecklistReferences(changed, comparisonChecklistSingle); err == nil {
				t.Fatal("invalid comparison checklist evidence was accepted")
			}
		})
	}
	for _, tc := range []struct {
		name  string
		alter func(value.Map, value.Map)
	}{
		{"duplicate", func(_ value.Map, row value.Map) { row["evidence"] = []any{"findings", "findings"} }},
		{"out-of-row", func(_ value.Map, row value.Map) { row["evidence"] = []any{"evidence", "alternative_coverage"} }},
		{"dangling second reference", func(report, row value.Map) {
			row["evidence"] = []any{"solutions", "evidence"}
			delete(report, "evidence")
		}},
		{"nonempty set required", func(_ value.Map, row value.Map) { row["evidence"] = []any{} }},
		{"completed reason is absent", func(_ value.Map, row value.Map) { row["reason"] = "" }},
	} {
		t.Run("v2-"+tc.name, func(t *testing.T) {
			t.Parallel()
			changed := value.Clone(subset).(value.Map)
			tc.alter(changed, value.Obj(value.List(changed["checklist"])[2]))
			if err := validateComparisonChecklistReferences(changed, comparisonChecklistSubset); err == nil {
				t.Fatal("invalid reference set was accepted")
			}
		})
	}
}
