package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestFirstDraftCommitCompletionRetainsExactPrimary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newNativeContinuationFixture(t)
	if err := f.control.Transition(ctx, "running"); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(ctx, f.directory, "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(ctx, f.directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "Base"); err != nil {
		t.Fatal(err)
	}
	head, err := tasks.Git(ctx, f.directory, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	base := strings.TrimSpace(string(head))
	store, err := tasks.NewRepository(f.loc, "github.com/o/r", f.directory)
	if err != nil {
		t.Fatal(err)
	}
	sdk := f.worker()
	sdk.Provider, sdk.Model = agents.Claude, "claude-fixture"
	r := Runtime{Directory: f.directory, Locations: f.loc, Repository: "path:" + f.directory}
	sdk.ToolsContext = func(ctx context.Context, request Request) ([]agents.Tool, error) {
		return r.RepositoryToolsContext(ctx, false, request)
	}
	definition := LeafDefinition{Store: store, Config: f.loader, Directory: f.directory, ReadOnly: true,
		Execution: func(request Request) (value.Map, error) {
			return sdk.ExecutionIdentity(request, "offline-first-draft"), nil
		}}
	worker := &ManagedWorker{Worker: sdk, Store: store, Start: tasks.StartOptions{Run: f.id, Cycle: f.id},
		Spec: func(ctx context.Context, request Request) (value.Map, error) {
			return definition.spec(ctx, request, filepath.Join(f.runtime, ".universal-runtime"))
		}}
	r.Engine = &Engine{Worker: worker, Config: f.loader, Lifecycle: f.control}
	rules, governing, err := r.commitSettings()
	if err != nil {
		t.Fatal(err)
	}
	before := gitstate.WorkspaceSnapshot{Head: base, Files: map[string]gitstate.FileState{
		"answer.go": {Kind: "file", Hash: value.Hash([]byte("package fixture\n"))},
	}}
	implementation := value.Map{"task_id": strings.Repeat("c", 32)}
	firstDraft := value.Map{"requirements": value.Map{"text": strings.Repeat("Keep both ordered revisions and the exact targeted test scope. ", 88)},
		"selected_design": value.Map{"approach": "Edit the answer for the first publication and defer label repair until after CI."}}
	request := Request{ID: f.id + "/commit-preparation", Role: "reviewer", commitAssessment: true, commitFirstDraft: firstDraft,
		Invocation: config.Invocation{Skill: commitAssessmentSkill, Required: true}, Checklist: tasks.CompletionChecklist(),
		Inputs: value.Map{"first_draft": firstDraft, "owned_changes": []any{"answer.go"},
			"workspace": before, "whole_series": value.Map{"base": base}, "implementation": implementation,
			"configuration": governing, "commit_rules": rules,
			"implementation_validation": []any{value.Map{"operation_id": "go-test:answer_test.go:TestFixtureSmoke", "receipt_hash": strings.Repeat("a", 64)}}},
		decisionDelivery: &decisionAssignmentDelivery{sources: map[string]decisions.Source{}}}
	var rows []any
	for n := range 17 {
		rows = append(rows, value.Map{"decision": value.Map{"id": fmt.Sprintf("commitment-%02d", n), "status": "provisional",
			"constraint": strings.Repeat("Preserve every applicable requirement. ", 28)}, "applicability": "applicable"})
	}
	request = request.withControllerEvidence("repository_decisions", value.Map{
		"commitments": rows, "proof_source_fingerprint": value.MustDigest(request.decisionDelivery.sources),
	})
	request.firstDraftCompletion, err = r.pinFirstDraftCompletion(ctx, request)
	if err != nil || !request.firstDraftCompletion {
		t.Fatal("new Claude first-draft assessment was not pinned", err)
	}
	originalInputs := value.Clone(request.Inputs)
	groups := []gitstate.CommitGroup{{Paths: []string{"answer.go"}, Message: "Prepare original failing draft"}}
	accepted := completionFixtureReport(value.Map{"complete": true, "summary": "Verified the first draft and retained selected validation.",
		"findings": []any{}, "evidence": []any{"exact recorded validation receipt"}})
	primary := value.Merge(accepted, value.Map{"groups": groups, "concerns": []any{},
		"summary": strings.Repeat("The original review considered each assigned boundary. ", 79)})
	primary["checklist"] = append(value.List(primary["checklist"]), value.Clone(value.List(primary["checklist"])[2]))
	if err := tasks.ValidateChecklistReport(request.Checklist, primary); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatal("duplicated validation row did not fail closed", err)
	}
	primaryBytes, err := value.Canonical(primary)
	if err != nil {
		t.Fatal(err)
	}
	checkBytes, err := value.Canonical(accepted)
	if err != nil {
		t.Fatal(err)
	}
	primaryCalls, checks := 0, 0
	sdk.Backend = leafBackend(func(ctx context.Context, invocation agents.Request) (agents.Response, error) {
		payload, err := value.Object([]byte(invocation.Prompt[strings.IndexByte(invocation.Prompt, '{'):]))
		if err != nil {
			return agents.Response{}, err
		}
		inputs := value.Obj(payload["inputs"])
		if !value.Equal(firstDraft, inputs["first_draft"]) || !value.Equal(request.Inputs["implementation_validation"], inputs["implementation_validation"]) {
			return agents.Response{}, errors.New("native delivery changed exact first-draft requirements or the validation receipt")
		}
		if inputs["completion_only"] != true {
			primaryCalls++
			if invocation.Agent.OutputSchema == nil || !strings.Contains(invocation.Agent.Instructions, "one checklist row per ID") {
				return agents.Response{}, errors.New("pinned primary lost its native schema or checklist guidance")
			}
			return agents.Response{Text: string(primaryBytes), Structured: json.RawMessage(primaryBytes)}, nil
		}
		checks++
		original := value.Obj(value.Obj(value.Obj(inputs["primary_assignment"])["request"])["inputs"])
		if !value.Equal(inputs["primary_report"], primary) ||
			value.Obj(original["first_draft"])["delivery_reference"] != "inputs.first_draft" ||
			value.Obj(original["implementation_validation"])["delivery_reference"] != "inputs.implementation_validation" ||
			!strings.Contains(invocation.Agent.Instructions, "complete original primary report") ||
			invocation.Agent.OutputSchema != nil {
			return agents.Response{}, errors.New("completion changed the immutable primary, lost its references, or used the primary schema")
		}
		read := validationTool(t, invocation.Agent.Tools, "read_assigned_decision")
		if _, err := read.Execute(ctx, json.RawMessage(`{"kind":"decision","id":"commitment-00","offset":0}`)); err != nil {
			return agents.Response{}, err
		}
		return agents.Response{Text: string(checkBytes)}, nil
	})

	execute := func(ctx context.Context) (Outcome, error) {
		return r.Engine.execute(ctx, request, []string{config.DevelopSkill})
	}
	out, err := execute(ctx)
	if out.Complete || out.NativeEvidence == nil || primaryCalls != 1 || checks != 0 {
		t.Fatalf("duplicate checklist did not block its exact original primary: %v [%d, %d]", err, primaryCalls, checks)
	}
	_, capture, _, err := worker.prepare(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	captured, err := store.CapturedAssignment(capture)
	if err != nil || !value.Equal(value.Obj(captured["execution"])["first_draft_commit_completion"], tasks.FirstDraftCommitCompletionVersion) {
		t.Fatal("original durable assignment lost its delivery identity", err)
	}
	checked, err := execute(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}))
	if err != nil || !checked.Complete || primaryCalls != 1 || checks != 1 ||
		!value.Equal(out.NativeEvidence, checked.NativeEvidence) || !value.Equal(checked.Report["groups"], value.Clone(groups)) ||
		len(value.List(checked.Report["completion_evidence"])) != 1 {
		t.Fatalf("independent completion: complete=%t, native unchanged=%t, groups unchanged=%t, evidence=%d, primary=%d, checks=%d: %v", checked.Complete, value.Equal(out.NativeEvidence, checked.NativeEvidence), value.Equal(checked.Report["groups"], value.Clone(groups)), len(value.List(checked.Report["completion_evidence"])), primaryCalls, checks, err)
	}
	proof, err := r.firstDraftCompletionProof(ctx, request.ID, checked.NativeEvidence)
	if err != nil {
		t.Fatal(err)
	}
	scope := gitstate.CommitScope{Task: request.ID, Assessment: checked.NativeEvidence, AssessmentCompletion: proof, Implementation: implementation,
		Base: base, Governing: governing, Rules: rules}
	plan := gitstate.CommitPlan{Task: scope.Task, Assessment: scope.Assessment, AssessmentCompletion: scope.AssessmentCompletion, Implementation: scope.Implementation,
		Base: base, Governing: governing, Rules: rules, Before: before, Groups: groups, Paths: []string{"answer.go"}, ReceiptPaths: []string{"answer.go"}}
	journal, err := value.Canonical(plan)
	if err != nil {
		t.Fatal(err)
	}
	var restored gitstate.CommitPlan
	if err := json.Unmarshal(journal, &restored); err != nil {
		t.Fatal(err)
	}
	gate := r.commitPreparationGate(Request{ID: f.id}, scope)
	if err := gate(ctx, restored, "commit"); err != nil {
		t.Fatalf("real commit gate rejected the independently completed exact assessment: %v", err)
	}
	for _, invalid := range []struct {
		name string
		edit func(*gitstate.CommitPlan)
	}{
		{"missing proof", func(p *gitstate.CommitPlan) { p.AssessmentCompletion = nil }},
		{"forged proof digest", func(p *gitstate.CommitPlan) { p.AssessmentCompletion.SHA256 = strings.Repeat("0", 64) }},
		{"foreign store", func(p *gitstate.CommitPlan) { p.AssessmentCompletion.Repository = "github.com/o/foreign" }},
		{"changed groups", func(p *gitstate.CommitPlan) {
			p.Groups = []gitstate.CommitGroup{{Paths: []string{"answer.go"}, Message: "Different advice"}}
		}},
		{"changed workspace", func(p *gitstate.CommitPlan) { p.Before.Head = strings.Repeat("0", 40) }},
		{"changed implementation", func(p *gitstate.CommitPlan) { p.Implementation = value.Map{"task_id": strings.Repeat("0", 32)} }},
	} {
		var changed gitstate.CommitPlan
		if err := json.Unmarshal(journal, &changed); err != nil {
			t.Fatal(err)
		}
		invalid.edit(&changed)
		if err := gate(ctx, changed, "commit"); err == nil {
			t.Fatalf("real commit gate accepted %s", invalid.name)
		}
	}
	native, err := tasks.ValidateNativeReceipt(ctx, f.loc, request.ID, checked.NativeEvidence)
	if err != nil || native["text"] != string(primaryBytes) || !value.Equal(native["structured"], primary) {
		t.Fatal("completion replaced the malformed original native checklist or payload", err)
	}
	after, err := store.CapturedAssignment(capture)
	if err != nil || !value.Equal(after, captured) || !value.Equal(request.Inputs, originalInputs) {
		t.Fatal("completion mutated the exact retained assignment", err)
	}
	reused, err := execute(tasks.WithContinuation(ctx, tasks.Continuation{}))
	if err != nil || !reused.Complete || primaryCalls != 1 || checks != 1 || !value.Equal(reused.NativeEvidence, checked.NativeEvidence) {
		t.Fatal("normal resume did not reuse both accepted receipts", err)
	}
	ref := value.Obj(value.List(checked.Report["completion_evidence"])[0])
	receiptPath := filepath.Join(store.Root, "results", value.String(ref["file"]))
	artifact, err := storage.Read(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	artifact["original"] = "AA=="
	if err := storage.Write(receiptPath, artifact); err != nil {
		t.Fatal(err)
	}
	if err := gate(ctx, restored, "commit"); err == nil {
		t.Fatal("real commit gate accepted a changed independent receipt after journal reload")
	}
}

func TestFirstDraftCompletionReferencesOnlyExactDuplicates(t *testing.T) {
	t.Parallel()
	full := value.Map{"requirements": "exact admitted requirements", "selected_design": "staged edit"}
	original := value.Map{"first_draft": full, "unchanged": "same", "missing": "kept", "empty": nil}
	nested := value.Map{"id": "original", "inputs": original}
	wrap := func(input value.Map) value.Map {
		return value.Map{"inputs": value.Merge(input, value.Map{
			"primary_assignment": value.Map{"request": nested}, "primary_report": value.Map{"complete": true},
		})}
	}
	partial := value.Map{"requirements": "changed admitted requirements", "selected_design": "staged edit"}
	input := value.Map{"first_draft": partial, "unchanged": "same", "empty": nil}
	payload := wrap(input)
	if !deliverFirstDraftCompletionReferences(payload) {
		t.Fatal("the exact unchanged value should be referenced")
	}
	top := value.Obj(payload["inputs"])
	changed := value.Obj(value.Obj(value.Obj(top["primary_assignment"])["request"])["inputs"])
	if !value.Equal(changed, value.Merge(original, value.Map{"unchanged": value.Map{"delivery_reference": "inputs.unchanged"}})) ||
		!value.Equal(top["first_draft"], partial) || original["unchanged"] != "same" ||
		!value.Equal(top["primary_report"], value.Map{"complete": true}) {
		t.Fatal("projection changed missing, partial, original, or top-level evidence")
	}
	noMatch := wrap(value.Map{"first_draft": partial})
	before := value.MustDigest(noMatch)
	if deliverFirstDraftCompletionReferences(noMatch) || value.MustDigest(noMatch) != before {
		t.Fatal("an unequal input was replaced")
	}
}

func TestFirstDraftCommitCompletionKeepsLegacyAndCodex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newNativeContinuationFixture(t)
	if err := f.control.Transition(ctx, "running"); err != nil {
		t.Fatal(err)
	}
	sdk := f.worker()
	r := Runtime{Engine: &Engine{Config: f.loader, Lifecycle: f.control, Worker: &ManagedWorker{Worker: sdk}}}
	request := Request{ID: f.id + "/commit-preparation", Role: "reviewer", Invocation: config.Invocation{Skill: commitAssessmentSkill},
		commitAssessment: true, commitFirstDraft: value.Map{"requirements": "First draft."}}
	if pinned, err := r.pinFirstDraftCompletion(ctx, request); err != nil || pinned {
		t.Fatal("Codex acquired a Claude-only pin", err)
	}
	sdk.Provider, sdk.Model = agents.Claude, "claude-fixture"
	if _, err := f.control.Begin(ctx, request.ID, "legacy-exact-commit", false, -1); err != nil {
		t.Fatal(err)
	}
	if pinned, err := r.pinFirstDraftCompletion(ctx, request); err != nil || pinned {
		t.Fatal("existing unpinned commit review changed its contract", err)
	}
	completion := request
	completion.retainedCompletionCheck = true
	completion.Inputs = value.Map{"first_draft": request.commitFirstDraft, "completion_only": true, "primary_report": value.Map{"complete": true}}
	completion.Inputs["primary_assignment"] = value.Map{"request": value.Map{"inputs": value.Map{"first_draft": request.commitFirstDraft}}}
	legacyCfg, legacyPrompt, err := sdk.Prepare(ctx, completion)
	if err != nil {
		t.Fatal(err)
	}
	completion.firstDraftCompletion = true
	cfg, prompt, err := sdk.Prepare(ctx, completion)
	if err != nil || prompt != legacyPrompt || cfg.Instructions != legacyCfg.Instructions {
		t.Fatal("fitting native completion changed on delivery pin", err)
	}
}
