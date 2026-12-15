package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionPolicyMergedSuggestionEffectsRemainScoped(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"affected-dismiss", "affected-retained-dismiss", "unrelated-dismiss", "affected-commit", "inspect"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, request := dismissalWorkflow(t)
			api, remoteWrites := r.API, 0
			r.API = decisionAPI(func(ctx context.Context, method, path string, input value.Map) (any, error) {
				if method != "GET" {
					remoteWrites++
					return nil, errors.New("unexpected suggestion mutation")
				}
				return api.Call(ctx, method, path, input)
			})
			if boundary == "affected-retained-dismiss" {
				// An already prepared operation must recheck the current workflow
				// gate at journal dispatch, without discarding the retained intent.
				out, err := r.Engine.Execute(ctx, request)
				if err != nil || !out.Complete {
					t.Fatal("prepare original dismissal", out, err)
				}
				request.Inputs = value.Map{"action": "suggestion-dismiss", "operation": value.Obj(out.Report["suggestion"])["operation"]}
			}
			path := "tests/integration/_schema.py"
			if boundary == "unrelated-dismiss" {
				path = "docs/readme.md"
			}
			p := policyFixture(t, r.Locations, r.Repository, path, false)
			id := tasks.ID()
			r.Engine.Lifecycle = repairControl(t, r.Locations, id, p)
			request.ID, request.DecisionPolicies = id, p
			request.Inputs["action"] = "suggestion-dismiss"
			if boundary == "inspect" {
				request.Inputs["action"] = "suggestion-inspect"
			}
			if boundary == "affected-commit" {
				request.Inputs = value.Map{"action": "suggestion-prepare", "head": strings.Repeat("a", 40), "comment_id": 4902140698, "source_hash": "reviewed", "reason": "Reviewed change", "message": "Fix callback", "validation": "ci", "changes": []any{value.Map{"path": path, "before": "old", "after": "new"}}}
				// Exercise policy withholding with the owning permission enabled.
				ctx = context.WithValue(ctx, suggestionPolicyKey{}, suggestionPolicy{Owner: "dk-workflows:dk-pr-fix", Options: value.Map{"permissions": value.Map{"push_commits": true}}})
			}
			out, err := r.Engine.Execute(ctx, request)
			writes := r.Web.(*workflowFinding).writes
			if remoteWrites != 0 {
				t.Fatal("binding gate reached external commit operation", remoteWrites)
			}
			if strings.HasPrefix(boundary, "affected-") {
				if err == nil || !strings.Contains(err.Error(), "binding human gate") || out.Complete || writes != 0 {
					t.Fatal("binding gate allowed suggestion effect", out, err, writes)
				}
			} else if err != nil || !out.Complete || writes != map[bool]int{true: 1, false: 0}[boundary == "unrelated-dismiss"] {
				t.Fatal("unrelated authorized action/read blocked", out, err, writes)
			}
			state, err := policies.Read(ctx, r.Engine.Lifecycle)
			count := map[bool]int{true: 1, false: 0}[strings.HasPrefix(boundary, "affected-")]
			if boundary == "affected-commit" {
				count = 2 // commit and push have distinct exact-boundary permission
			}
			if err != nil || !value.Equal(state.Profile, p) || len(state.Questions) != count {
				t.Fatal("action gate did not retain exactly one scoped question", state, err)
			}
		})
	}
}

func TestDecisionPolicyMergedUnstructuredFeedbackRetainsNativeAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := suggestionRuntime(t)
	// Isolate controller classification and the engine's prepared native policy
	// boundary; production context refresh is covered by its own fixtures.
	r.Engine.BeforeLeaf, r.Engine.AfterLeaf = nil, nil
	id := tasks.ID()
	p := policyFixture(t, r.Locations, r.Repository, "sensitive.go", true)
	r.Engine.Lifecycle = repairControl(t, r.Locations, id, p)
	calls, captures := 0, 0
	r.Engine.Worker = workerFunc(func(_ context.Context, request Request) (Outcome, error) {
		calls++
		if len(request.policyClarifications) != 1 || request.policyClarifications[0].Interpretation != "Includes callback behavior" {
			t.Fatal("native feedback lost validated meaning", request.policyClarifications)
		}
		return complete(request, value.Map{"summary": "reviewed"}), nil
	})
	r.Engine.Freshness = func(context.Context, Request) (tasks.Capture, error) {
		captures++
		return tasks.Capture{Fingerprint: "native-original-input", Cacheable: true}, nil
	}
	request := Request{ID: id, DecisionPolicies: p, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-address"}, Inputs: value.Map{}}
	if r.Engine.isController(request) {
		t.Fatal("unstructured feedback classified as controller")
	}
	if out, err := r.Engine.Execute(ctx, request); err == nil || out.Complete || calls != 0 {
		t.Fatal("ambiguity reached native", out, err, calls)
	}
	state, err := policies.Read(ctx, r.Engine.Lifecycle)
	if err != nil || len(state.Questions) != 1 {
		t.Fatal(state, err)
	}
	for _, q := range state.Questions {
		if err = policies.AnswerQuestion(ctx, r.Engine.Lifecycle, r.policyResolver(), policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Includes callback behavior", Interpretation: "Includes callback behavior"}); err != nil {
			t.Fatal(err)
		}
	}
	if err = r.Engine.Lifecycle.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if out, err := r.Engine.Execute(ctx, request); err != nil || !out.Complete || calls != 1 || captures == 0 {
		t.Fatal("native boundary/capture bypassed", out, err, calls, captures)
	}
}
