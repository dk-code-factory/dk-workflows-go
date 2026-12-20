package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestBoundedDevelopmentReportIsScopedToManagedAlternatives(t *testing.T) {
	t.Parallel()
	assessment := Request{Role: "reviewer", BehaviorRole: "assessment", originalComparison: true, decisionDelivery: &decisionAssignmentDelivery{},
		Invocation: config.Invocation{Skill: "dk-workflows:dk-issue-alternatives"}}
	for _, provider := range []agents.Provider{agents.Claude, agents.Codex} {
		worker := &SDKWorker{Provider: provider}
		if got := worker.ExecutionIdentity(assessment, "fixture")["bounded_development_report"]; got != boundedDevelopmentReportVersion {
			t.Fatalf("%s did not pin bounded assessment report version: %v", provider, got)
		}
		if guide := boundedDevelopmentReportGuide(assessment); !strings.Contains(guide, "Leave competing approaches") || !strings.Contains(guide, "Omit introductory text") {
			t.Fatalf("%s assessment output still permits other stages' deliverables", provider)
		}
		for _, modify := range []func(*Request){
			func(r *Request) { r.decisionDelivery = nil },
			func(r *Request) { r.originalComparison = false },
			func(r *Request) { r.retainedCompletionCheck = true },
			func(r *Request) { r.Role = "implementation" },
			func(r *Request) { r.BehaviorRole = "other" },
			func(r *Request) { r.Invocation.Skill = "dk-workflows:dk-pr-alternatives" },
		} {
			other := assessment
			modify(&other)
			if boundedDevelopmentReportGuide(other) != "" || worker.ExecutionIdentity(other, "fixture")["bounded_development_report"] != nil {
				t.Fatalf("bounded report guidance changed an unrelated or under-budget assignment: %+v", other)
			}
		}
	}
	resolution := assessment
	resolution.BehaviorRole = "selection"
	resolution.Inputs = value.Map{"answer": value.Map{"choice": "a", "user_source": "exact-answer"}}
	if guide := boundedDevelopmentReportGuide(resolution); !strings.Contains(guide, `mode to "manual"`) ||
		!strings.Contains(guide, "exact supplied choice and user_source as nonempty strings") ||
		!strings.Contains(guide, "rejection_reasons object mapping each other option ID") || strings.Contains(guide, `mode to "auto"`) {
		t.Fatal("bounded resolution lost its sourced manual selection contract")
	}
	worker := &SDKWorker{Provider: agents.Antigravity, Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}
	if _, _, err := worker.Prepare(context.Background(), assessment); err == nil || !strings.Contains(err.Error(), "requires verified native restrictions") {
		t.Fatalf("bounded report enabled an unsupported provider: %v", err)
	}
}

func TestDevelopmentAssessmentWorkTypesMatchValidator(t *testing.T) {
	t.Parallel()
	report := issueAssessment()
	report["evidence"] = []any{"issue:7"}
	rubric := value.Obj(value.List(report["rubrics"])[0])
	for _, work := range []struct {
		assessment string
		rubric     string
		valid      bool
	}{
		{"small_fix", "small_fix", true},
		{"small-fix-phased", "small-fix", false},
		{"small_fix", "small-fix", false},
		{"small_fix", "feature", false},
		{"feature", "feature", true},
		{"mixed", "small_fix", false},
	} {
		report["work_type"], rubric["work_type"] = work.assessment, work.rubric
		if err := alternatives.Assessment(report); (err == nil) != work.valid {
			t.Errorf("assessment %q, rubric %q: %v", work.assessment, work.rubric, err)
		}
	}
	report["work_type"], rubric["work_type"] = "mixed", "small_fix"
	feature := value.Merge(rubric, value.Map{"id": "feature-scope", "work_type": "feature"})
	report["rubrics"] = []any{rubric, feature}
	if err := alternatives.Assessment(report); err != nil {
		t.Fatalf("mixed assessment with both rubric types: %v", err)
	}
}

func TestDevelopmentAlternativesSDKValidationUsesReadOnlyEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestFixtureSmoke"}
	r, request := nativeValidationFixture(t, "ci", map[string]string{
		"answer_test.go": `package fixture
import "testing"
func TestFixtureSmoke(t *testing.T) {}
func TestUnselected(t *testing.T) { t.Fatal("broad tests must stay in CI") }
`,
	}, selected)
	implementation := request
	request.Role, request.BehaviorRole = "reviewer", "assessment"
	request.originalComparison = true
	request.Invocation.Skill = "dk-workflows:dk-issue-alternatives"
	operation := GoTestOperationID(selected)
	worker := &SDKWorker{Provider: agents.Claude, Config: r.Validation.Config}
	if got := worker.ExecutionIdentity(request, "fixture")["development_alternatives_validation"]; got != developmentAlternativesValidationVersion {
		t.Fatalf("under-budget reviewer did not pin its validation contract: %v", got)
	}

	review := projectSDKTools(t, r, request, agents.Claude)
	for _, tool := range review.Tools {
		if tool.Name == "run_validation" {
			t.Fatal("read-only alternatives review was offered test execution")
		}
	}
	policy, err := validationTool(t, review.Tools, "validation_policy").Execute(ctx, []byte(`{}`))
	if err != nil || !value.Equal(value.Obj(policy)["available_operations"], []string{operation}) {
		t.Fatalf("reviewer lost access to exact planned test scope: %v (%v)", policy, err)
	}
	validationTool(t, review.Tools, "refresh_validation")
	receipt, err := runValidation(validationTool(t, review.Tools, "validation_receipt"), operation)
	if err != nil || value.Obj(receipt)["state"] != "not-started" || value.Int(value.Obj(receipt)["attempts"]) != 0 {
		t.Fatalf("reviewer inspection did not preserve missing execution: %v (%v)", receipt, err)
	}

	ordinary := request
	ordinary.originalComparison = false
	ordinaryReview := projectSDKTools(t, r, ordinary, agents.Claude)
	if worker.ExecutionIdentity(ordinary, "fixture")["development_alternatives_validation"] != nil ||
		strings.Contains(ordinaryReview.Instructions, "source-based check") {
		t.Fatal("ordinary reviewer inherited managed alternatives' validation contract")
	}
	if receipt, err := runValidation(validationTool(t, ordinaryReview.Tools, "run_validation"), operation); receipt != nil ||
		err == nil || !strings.Contains(err.Error(), "requires an implementation assignment") {
		t.Fatalf("broker execution gate changed: %v (%v)", receipt, err)
	}

	action := projectSDKTools(t, r, implementation, agents.Claude)
	executed, err := runValidation(validationTool(t, action.Tools, "run_validation"), operation)
	result := value.Obj(executed)
	if err != nil || result["selected_test_result"] != "pass" || result["process_joined"] != true || value.Obj(result["execution_receipt"])["hash"] == nil {
		t.Fatalf("implementation lost approved targeted execution and receipt: %v (%v)", result, err)
	}
}
