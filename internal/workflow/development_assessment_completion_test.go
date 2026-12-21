package workflow

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestBoundedAssessmentCompletionRetainsExactPrimaryReview(t *testing.T) {
	t.Parallel()
	t.Run("inline", func(t *testing.T) { testBoundedAssessmentCompletion(t, false) })
	t.Run("reference-duplicates", func(t *testing.T) { testBoundedAssessmentCompletion(t, true) })
}

func testBoundedAssessmentCompletion(t *testing.T, overflow bool) {
	t.Helper()
	ctx := context.Background()
	f := newNativeContinuationFixture(t)
	if _, err := tasks.Git(ctx, f.directory, "init"); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.NewRepository(f.loc, "github.com/o/r", f.directory)
	if err != nil {
		t.Fatal(err)
	}
	text := "Assess the staged answer and label edits and the selected smoke test."
	if overflow {
		text += strings.Repeat(" Assess each phase against the exact fixture requirements.", 24)
	}
	requirements := value.Map{"text": text, "source": "issue:7", "criteria": []string{"Verify the assigned test scope."}}
	invocation := config.Invocation{Skill: "dk-workflows:dk-issue-alternatives", Instructions: "Assess the complete issue."}
	options, err := f.loader.Effective(invocation.Skill, "", "", invocation.Options)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{
		ID: f.id + "/issue-alternatives/assessment", Role: "reviewer", BehaviorRole: "assessment", originalComparison: true,
		Invocation: invocation, Validate: alternatives.Assessment,
		Inputs: value.Map{"requirements": requirements, "original_request": text, "alternatives_options": options.Options,
			"target_revision": value.MustDigest(requirements), "parameters": value.Map{"mode": "automatic"}},
		decisionDelivery: &decisionAssignmentDelivery{sources: map[string]decisions.Source{}},
	}
	var rows []any
	if overflow {
		for i := range 17 {
			rows = append(rows, value.Map{"decision": value.Map{"id": fmt.Sprintf("assessment-commitment-%d", i), "status": "provisional",
				"constraint": strings.Repeat("Preserve every applicable requirement. ", 31)}, "applicability": "applicable"})
		}
	}
	request = request.withControllerEvidence("repository_decisions", value.Map{
		"commitments": rows, "proof_source_fingerprint": value.MustDigest(request.decisionDelivery.sources),
	})
	inputDigest := value.MustDigest(request.Inputs)

	full := value.Merge(issueAssessment(), value.Map{
		"complete": true, "evidence": []any{"issue:7"}, "findings": []any{}, "summary": "Review of the planned tests.",
	})
	if overflow {
		full["summary"] = strings.Repeat("Retained assessment findings. ", 165)
	}
	accepted := completionFixtureReport(full)
	rejected := value.Clone(accepted).(value.Map)
	for i, raw := range value.List(rejected["checklist"]) {
		if value.Obj(raw)["id"] == "validation" {
			value.List(rejected["checklist"])[i] = value.Map{"id": "validation", "status": "unfinished",
				"reason": "The future implementation test has not yet run."}
		}
	}
	original, err := value.Canonical(rejected)
	if err != nil {
		t.Fatal(err)
	}
	check, err := value.Canonical(accepted)
	if err != nil {
		t.Fatal(err)
	}
	sdk := f.worker()
	sdk.Provider, sdk.Model = agents.Claude, "claude-fixture"
	runtime := &Runtime{Directory: f.directory, Locations: f.loc}
	sdk.ToolsContext = func(ctx context.Context, request Request) ([]agents.Tool, error) {
		return runtime.RepositoryToolsContext(ctx, false, request)
	}
	primaryCalls, completionCalls := 0, 0
	sdk.Backend = leafBackend(func(_ context.Context, invocation agents.Request) (agents.Response, error) {
		start := strings.IndexByte(invocation.Prompt, '{')
		if start <= 0 || !strings.Contains(invocation.Prompt[:start], "assigned leaf responsibility") {
			t.Fatal("lost the admitted skill preamble")
		}
		wire, err := value.Object([]byte(invocation.Prompt[start:]))
		if err != nil {
			return agents.Response{}, err
		}
		for _, tool := range invocation.Agent.Tools {
			if tool.Name == "run_validation" || tool.Name == "apply_file_effect" {
				t.Fatalf("assessment exposed %s", tool.Name)
			}
		}
		_ = validationTool(t, invocation.Agent.Tools, "read_assigned_decision")
		assessmentChecklist := value.Obj(wire["completion_checklist"])
		for _, raw := range value.List(assessmentChecklist["items"]) {
			item := value.Obj(raw)
			if item["id"] == "validation" {
				guide := value.String(item["text"])
				if !strings.Contains(guide, "when the assigned review is supported") ||
					!strings.Contains(guide, "Mark unfinished if required review evidence is missing") ||
					!strings.Contains(guide, "Later implementation tests and CI remain required") {
					t.Fatal("assessment validation confused the review with later mandatory execution")
				}
			}
		}
		inputs := value.Obj(wire["inputs"])
		if !value.Equal(inputs["requirements"], requirements) {
			t.Fatal("assessment lost the exact requirements")
		}
		if inputs["completion_only"] != true {
			primaryCalls++
			if inputs["original_request"] != text || !value.Equal(inputs["alternatives_options"], options.Options) {
				t.Fatal("primary assessment did not retain original inline inputs")
			}
			return agents.Response{Text: string(original)}, nil
		}
		completionCalls++
		primary := value.Obj(inputs["primary_assignment"])
		primaryInputs := value.Obj(value.Obj(primary["request"])["inputs"])
		if !value.Equal(inputs["primary_report"], rejected) {
			t.Fatal("completion lost original assessment fields or unfinished checklist")
		}
		if overflow {
			if value.Obj(primaryInputs["requirements"])["delivery_reference"] != "inputs.requirements" ||
				value.Obj(inputs["original_request"])["delivery_reference"] != "inputs.requirements.text" ||
				value.Obj(primaryInputs["original_request"])["delivery_reference"] != "inputs.requirements.text" ||
				value.Obj(primaryInputs["alternatives_options"])["delivery_reference"] != "options" ||
				!value.Equal(wire["options"], options.Options) {
				t.Fatal("oversized completion did not preserve exact references to shared inputs")
			}
		} else if !value.Equal(primaryInputs["requirements"], requirements) ||
			inputs["original_request"] != text || primaryInputs["original_request"] != text {
			t.Fatal("small completion changed its inline request shape")
		}
		return agents.Response{Text: string(check)}, nil
	})
	definition := LeafDefinition{Store: store, Config: f.loader, Directory: f.directory, ReadOnly: true,
		Execution: func(r Request) (value.Map, error) { return sdk.ExecutionIdentity(r, "offline-bounded-assessment"), nil }}
	worker := ManagedWorker{Worker: sdk, Store: store, Start: tasks.StartOptions{Run: f.id, Cycle: f.id},
		Spec: func(ctx context.Context, r Request) (value.Map, error) {
			return definition.spec(ctx, r, filepath.Join(f.runtime, ".universal-runtime"))
		}}
	out, err := worker.Execute(ctx, request)
	if err != nil || out.Complete || primaryCalls != 1 || completionCalls != 0 {
		t.Fatalf("inconsistent primary should require completion-only checking: complete=%t primary=%d checks=%d err=%v", out.Complete, primaryCalls, completionCalls, err)
	}
	native, err := tasks.ValidateNativeReceipt(ctx, f.loc, request.ID, out.NativeEvidence)
	if err != nil || native["text"] != string(original) {
		t.Fatalf("original incomplete assessment receipt was not kept verbatim: %v", err)
	}
	checked, err := worker.Execute(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}), request)
	if err != nil || !checked.Complete || primaryCalls != 1 || completionCalls != 1 || !value.Equal(checked.NativeEvidence, out.NativeEvidence) ||
		value.MustDigest(request.Inputs) != inputDigest {
		t.Fatalf("retained completion changed the primary or failed to finish: complete=%t primary=%d checks=%d err=%v", checked.Complete, primaryCalls, completionCalls, err)
	}
}
