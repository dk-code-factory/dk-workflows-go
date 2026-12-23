package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestCIRepairCommitPurposeRequiresExactControllerEvidence(t *testing.T) {
	t.Parallel()
	original := tasks.ID()
	evidence := value.Map{"origin": value.Map{"request": original}, "proof": value.Map{"request": original}}
	authority := &developmentAuthority{
		ID: original, Evidence: value.MustDigest(evidence), Control: &tasks.Workflow{},
		Original: plugin.Input{SelectedDevelopment: &plugin.DevelopmentAdmission{}},
		Current:  func(context.Context) error { return nil },
	}
	r := &Runtime{}
	for _, test := range []struct {
		name string
		bind bool
		edit bool
	}{
		{name: "lookalike without controller proof"},
		{name: "tampered after controller proof", bind: true, edit: true},
		{name: "different proof even when controller bound", bind: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			forged := value.Merge(evidence, value.Map{"proof": value.Map{"request": "other"}})
			if test.edit {
				forged = value.Merge(evidence, nil)
			}
			request := Request{development: authority, Inputs: value.Map{"development_alternatives": forged}}
			if test.bind {
				request = request.withControllerEvidence("development_alternatives", forged)
			}
			if test.edit {
				value.Obj(request.Inputs["development_alternatives"])["origin"] = value.Map{"request": "other"}
			}
			if got, err := r.ciRepairCommitPurpose(context.Background(), request); err == nil || got != nil {
				t.Fatalf("manufactured purpose was accepted: %v, %v", got, err)
			}
		})
	}
}

func TestCommitAssessmentReviewsOnlyCitedImplementationValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	r, implementation := nativeValidationFixture(t, "ci", map[string]string{"answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"}, selected)
	root := tasks.ID()
	implementation.ID = root + "/implementation"
	operation := GoTestOperationID(selected)
	run := func(request Request) string {
		t.Helper()
		tools, err := r.RepositoryToolsContext(ctx, false, request)
		if err != nil {
			t.Fatal(err)
		}
		result, err := runValidation(validationTool(t, tools, "run_validation"), operation)
		if err != nil || value.Obj(result)["selected_test_ran"] != true {
			t.Fatalf("fixture did not execute selected test: %v", err)
		}
		return value.String(value.Obj(value.Obj(result)["execution_receipt"])["hash"])
	}
	cited := run(implementation)
	unrelated := implementation
	unrelated.ID = tasks.ID() + "/implementation"
	foreign := run(unrelated)
	uncited := run(implementation)

	body, err := value.Canonical(value.Map{"complete": true, "summary": "selected test done", "findings": []any{},
		"evidence": []any{foreign, "Selected test receipt: " + cited}})
	if err != nil {
		t.Fatal(err)
	}
	id := tasks.ID()
	native := value.Map{"taskId": id, "text": string(body), "cost": value.Map{"status": "completed"}}
	if err := tasks.SaveNativeReceipt(ctx, r.Locations, implementation.ID, native); err != nil {
		t.Fatal(err)
	}
	ref, err := tasks.NativeReceiptReference(ctx, r.Locations, implementation.ID, id, body, native)
	if err != nil {
		t.Fatal(err)
	}
	review := implementation
	review.ID, review.Role, review.commitAssessment, review.commitImplementation = root+"/commit-preparation", "reviewer", true, ref
	review.Invocation.Skill = commitAssessmentSkill
	review.commitFirstDraft = value.Map{"requirements": "Retain the accepted first draft."}
	store, err := r.Validation.executionStore()
	if err != nil {
		t.Fatal(err)
	}
	before, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := r.commitImplementationValidation(ctx, review)
	if err != nil || len(receipts) != 1 || receipts[0]["receipt_hash"] != cited || receipts[0]["process_joined"] != true ||
		receipts[0]["inputs_current_at_execution"] != true || receipts[0]["selected_test_result"] != "pass" {
		t.Fatalf("receipt review did not select the exact cited implementation result: %v, %v", receipts, err)
	}
	review.Inputs = value.Map{"implementation_validation": receipts}
	worker := SDKWorker{Provider: agents.Claude, Model: "claude-test", Directory: r.Directory, Config: r.Validation.Config,
		ToolsContext: func(ctx context.Context, request Request) ([]agents.Tool, error) {
			return r.RepositoryToolsContext(ctx, false, request)
		}}
	agent, prompt, err := worker.Prepare(ctx, review)
	if err != nil || !strings.Contains(prompt, cited) || strings.Contains(prompt, foreign) || strings.Contains(prompt, uncited) {
		t.Fatalf("native review did not receive only the original test evidence: %v", err)
	}
	validationTool(t, agent.Tools, "validation_policy")
	for _, tool := range agent.Tools {
		if tool.Name == "run_validation" || tool.Name == "refresh_validation" || tool.Name == "validation_receipt" {
			t.Fatalf("unexpected commit review capability: %s", tool.Name)
		}
	}
	after, err := store.Read()
	if err != nil || !value.Equal(before, after) {
		t.Fatalf("historical read changed project execution accounting: %v", err)
	}
}

func TestCommitAssessmentStructuredRewriteKeepsOriginalProjection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	root := tasks.ID()
	request := Request{ID: root + "/commit-preparation", Role: "reviewer", commitAssessment: true,
		commitFirstDraft: value.Map{"requirements": "Review the existing series."},
		Invocation:       config.Invocation{Skill: commitAssessmentSkill},
		Checklist:        tasks.CompletionChecklist(), nativeOutputSchema: commitAssessmentOutputSchema()}
	groups := []gitstate.RewriteGroup{{Sources: []string{"accepted-owned"}, Changes: []gitstate.RewriteChange{{Path: "readme", Content: "fixture", Mode: 0644}}, Message: "Scope accepted change"}}
	report := value.Map{"complete": true, "summary": "Reviewed original authors and history", "findings": []any{}, "evidence": []any{"supplied review evidence"},
		"rewrite_groups": groups, "checklist": []any{}}
	for _, name := range []string{"scope", "evidence", "validation", "deliverables"} {
		report["checklist"] = append(value.List(report["checklist"]), value.Map{"id": name, "status": "completed", "evidence": []any{"supplied review evidence"}})
	}
	body, err := value.Canonical(report)
	if err != nil {
		t.Fatal(err)
	}
	const text = "Private reporter commentary preceding a conflicting report.\n{\"complete\":false}"
	worker := SDKWorker{Provider: agents.Claude, Model: "claude-test", Directory: dir, Config: config.Loader{Locations: loc},
		Backend: leafBackend(func(_ context.Context, _ agents.Request) (agents.Response, error) {
			return agents.Response{Text: text, Structured: json.RawMessage(body)}, nil
		})}
	worker.OnResult = worker.RecordResult
	out, err := worker.Execute(ctx, request)
	if err != nil || !out.Complete || !value.Equal(out.Report, value.Clone(report)) {
		t.Fatalf("SDK rejected an exact rewrite report without regular groups: %v", err)
	}
	store, err := tasks.NewRepository(loc, "github.com/o/r", dir)
	if err != nil {
		t.Fatal(err)
	}
	capture := tasks.Capture{Components: value.Map{
		"task": value.Map{"id": request.ID}, "native_review": value.Map{"skill_version": tasks.StructuredCommitAssessmentVersion},
	}}
	binding, err := store.PrimaryReceiptReference(ctx, capture, out.Original, out.NativeReceipt)
	if err != nil {
		t.Fatal(err)
	}
	plan := gitstate.CommitPlan{Task: request.ID, Assessment: binding, RewriteGroups: groups}
	if err := gitstate.VerifyCommitAssessment(ctx, loc, plan); err != nil {
		t.Fatal(err)
	}
	retained, err := tasks.ValidateNativeReceipt(ctx, loc, request.ID, binding)
	if err != nil || retained["text"] != text {
		t.Fatalf("native text was lost: %v", err)
	}
	plan.RewriteGroups = append([]gitstate.RewriteGroup(nil), groups...)
	plan.RewriteGroups[0].Message = "Different message"
	if err := gitstate.VerifyCommitAssessment(ctx, loc, plan); err == nil {
		t.Fatal("a rewrite differing from the recorded structured report was accepted")
	}
	withoutContract := value.Obj(value.Clone(binding))
	delete(withoutContract, "output_contract")
	plan.Assessment, plan.RewriteGroups = withoutContract, groups
	if err := gitstate.VerifyCommitAssessment(ctx, loc, plan); err == nil {
		t.Fatal("receipt joined using raw output after losing the captured contract")
	}

	// Recovery must still reject a report that says complete despite a real blocker.
	report["concerns"] = []any{"Existing authorship cannot be verified for this rewrite."}
	body, err = value.Canonical(report)
	if err != nil {
		t.Fatal(err)
	}
	out, err = worker.Execute(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	plan.Assessment, err = store.PrimaryReceiptReference(ctx, capture, out.Original, out.NativeReceipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := gitstate.VerifyCommitAssessment(ctx, loc, plan); err == nil || err.Error() != "commit assessment incomplete" {
		t.Fatalf("complete report with a genuine blocker passed recovery: %v", err)
	}
}

func TestCIRepairCommitAssessmentRequiresBoundedOriginalStructuredOutput(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, want string }{
		{"oversized-native-text", "output exceeds reserved 8 KB"},
		{"oversized-structured", "output exceeds reserved 8 KB"},
		{"raw-only", "invalid structured output"},
		{"material-blocker", "commit assessment incomplete"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			loc := storage.Locations{Home: t.TempDir()}
			head, tree := strings.Repeat("a", 40), strings.Repeat("b", 40)
			series := value.Map{"head": head, "tree": tree, "commits": []any{value.Map{"commit": head, "tree": tree}}}
			before := gitstate.WorkspaceSnapshot{Head: head}
			request := Request{ID: tasks.ID() + "/ci-repair/" + strings.Repeat("c", 64) + "/commit-preparation", Role: "reviewer", commitAssessment: true,
				Inputs: value.Map{"whole_series": series, "workspace": before}, Invocation: config.Invocation{Skill: commitAssessmentSkill},
				Checklist: tasks.CompletionChecklist(), nativeOutputSchema: commitAssessmentOutputSchema()}
			request, err := (&Runtime{}).bindCIRepairCommitReview(ctx, request, Request{ciFailureRound: value.Map{"head": head, "workflows": []any{value.Map{"run_id": 11, "attempt": 1}}}},
				head, before, series)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(commitAssessmentGuide(request), "post_failure_purpose") ||
				value.Obj(request.Inputs[ciRepairCommitReviewInput])["guidance"] != nil {
				t.Fatal("retained typed repair received new review guidance")
			}
			groups := []gitstate.CommitGroup{{Paths: []string{"answer.go"}, Message: "Repair the exact fixture label"}}
			report := completionFixtureReport(value.Map{"complete": true, "summary": "Reviewed the owned repair.", "findings": []any{},
				"evidence": []any{"Exact published tree and pending path"}, "concerns": []any{}, "groups": groups})
			if test.name == "oversized-structured" {
				report["summary"] = strings.Repeat("x", 8193)
			}
			if test.name == "material-blocker" {
				report["concerns"] = []any{"The exact published commit has an unverified required trailer."}
			}
			body, err := value.Canonical(report)
			if err != nil {
				t.Fatal(err)
			}
			native := agents.Response{Text: "Original SDK commentary.", Structured: body}
			if test.name == "oversized-native-text" {
				native.Text = strings.Repeat("x", 8193)
			}
			if test.name == "raw-only" {
				native.Text, native.Structured = string(body), nil
			}
			worker := SDKWorker{Provider: agents.Claude, Model: "claude-fixture", Directory: t.TempDir(), Config: config.Loader{Locations: loc},
				Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) { return native, nil })}
			worker.OnResult = worker.RecordResult
			out, err := worker.Execute(ctx, request)
			if out.NativeReceipt["text"] != native.Text {
				t.Fatal("SDK changed the original native result")
			}
			if test.name == "material-blocker" {
				if err != nil || !out.Complete {
					t.Fatal("fake native result did not reach the exact Go commit acceptance gate", err)
				}
				store, storeErr := tasks.NewRepository(loc, "github.com/o/r", worker.Directory)
				if storeErr != nil {
					t.Fatal(storeErr)
				}
				capture := tasks.Capture{Components: value.Map{"task": value.Map{"id": request.ID},
					"native_review": value.Map{"skill_version": tasks.StructuredCIRepairCommitAssessmentVersion}}}
				ref, refErr := store.PrimaryReceiptReference(ctx, capture, out.Original, out.NativeReceipt)
				if refErr != nil {
					t.Fatal(refErr)
				}
				err = gitstate.VerifyCommitAssessment(ctx, loc, gitstate.CommitPlan{Task: request.ID, Assessment: ref, Groups: groups})
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected refusal containing %q, got %v", test.want, err)
			}
		})
	}
}
