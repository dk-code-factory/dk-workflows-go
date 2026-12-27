package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func suggestionRuntime(t *testing.T) *Runtime {
	t.Helper()
	loc := storage.Locations{Home: t.TempDir()}
	r := &Runtime{Engine: &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}, Locations: loc, Repository: "github.com/o/r", Directory: t.TempDir(), PR: "https://github.com/o/r/pull/1"}
	head := strings.Repeat("a", 40)
	r.API = decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			t.Fatal("unexpected write", method, path)
		}
		switch {
		case path == "repos/o/r/pulls/1":
			p := handlerPull(head)
			p["state"] = "open"
			return p, nil
		case path == "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case path == "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case path == "repos/o/r/pulls/comments/4902140698":
			return value.Map{"id": 4902140698, "html_url": r.PR + "#discussion_r4902140698", "pull_request_url": "https://api.github.com/repos/o/r/pulls/1", "user": value.Map{"login": "github-code-quality[bot]"}, "body": "Return a consistent tuple.", "updated_at": "2026-12-13T03:52:06Z", "path": "tests/integration/_schema.py", "commit_id": head, "side": "RIGHT", "line": 35}, nil
		case strings.Contains(path, "/check-runs?"):
			return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 1, "head_sha": head, "name": "targeted regression", "status": "completed", "conclusion": "success"}}}, nil
		case strings.Contains(path, "/status?"):
			return value.Map{"total_count": 0, "statuses": []any{}}, nil
		}
		return nil, fmt.Errorf("unexpected API path %s", path)
	})
	r.Bind()
	return r
}

func TestStructuredSuggestionActionsUseGoWithoutNativeWorker(t *testing.T) {
	t.Parallel()
	r := suggestionRuntime(t)
	request := Request{ID: "suggestion", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-address"}, Inputs: value.Map{"action": "suggestion-inspect", "comment_id": 4902140698}}
	out, err := r.Engine.Execute(context.Background(), request)
	if err != nil || !out.Complete || !value.Text(value.Obj(out.Report["suggestion"])["source_hash"]) {
		t.Fatal(out, err)
	}
	request.Inputs = value.Map{"action": "suggestion-dismiss", "comment_id": 4902140698, "source_hash": value.Obj(out.Report["suggestion"])["source_hash"], "reason": "The existing API intentionally accepts both tuple arities."}
	out, err = r.Engine.Execute(context.Background(), request)
	if err != nil || out.Complete || out.Report["complete"] != false || value.Obj(out.Report["suggestion"])["dismissed"] != false || value.Obj(out.Report["suggestion"])["status"] != "web_session_required" {
		t.Fatal(out, err)
	}
}

func TestSuggestionValidationUsesExactPublishedHead(t *testing.T) {
	t.Parallel()
	r := suggestionRuntime(t)
	for _, head := range []string{strings.Repeat("a", 40), strings.Repeat("c", 40)} {
		input := value.Map{"operation": "retained", "status": "verified", "receipt": value.Map{"commit": head}}
		out, err := r.ValidateSuggestion(context.Background(), input)
		if head == strings.Repeat("a", 40) {
			if err != nil || out["complete"] != true {
				t.Fatal(out, err)
			}
		} else if err == nil || out["complete"] != false || value.Obj(out["receipt"])["commit"] != head {
			t.Fatal("stale validation accepted or commit receipt lost", out, err)
		}
		if input["complete"] != nil {
			t.Fatal("validation mutated caller's original receipt")
		}
	}
}

func TestSuggestionFailedCIKeepsCommitReceiptForResume(t *testing.T) {
	t.Parallel()
	r := suggestionRuntime(t)
	api := r.API
	failing := true
	r.API = decisionAPI(func(ctx context.Context, method, path string, input value.Map) (any, error) {
		result, err := api.Call(ctx, method, path, input)
		if err == nil && failing && strings.Contains(path, "/check-runs?") {
			value.Obj(value.List(value.Obj(result)["check_runs"])[0])["conclusion"] = "failure"
		}
		return result, err
	})
	input := value.Map{"operation": "retained", "status": "verified", "receipt": value.Map{"commit": strings.Repeat("a", 40)}}
	out, err := r.ValidateSuggestion(context.Background(), input)
	if err == nil || out["complete"] != false || !value.Equal(out["receipt"], input["receipt"]) || out["operation"] != "retained" {
		t.Fatal("failed validation lost completed publication", out, err)
	}
	failing = false
	out, err = r.ValidateSuggestion(context.Background(), input)
	if err != nil || out["complete"] != true {
		t.Fatal("could not resume CI observation", out, err)
	}
}

func TestUnstructuredFeedbackRetainsNativeLeafBoundary(t *testing.T) {
	t.Parallel()
	r := suggestionRuntime(t)
	if err := r.Engine.Preflight(Request{ID: "ordinary", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-address"}}); err == nil {
		t.Fatal("unstructured feedback bypassed native preflight")
	}
	if _, err := r.Engine.Execute(context.Background(), Request{ID: "ordinary", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-address"}}); err == nil || !strings.Contains(err.Error(), "native worker") {
		t.Fatal("ordinary feedback silently became a controller success", err)
	}
}

func TestSuggestionCommitPreservesOwningInvocationPermissions(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"dk-workflows:dk-pr-fix", "dk-workflows:dk-pr-review"} {
		t.Run(owner, func(t *testing.T) {
			t.Parallel()
			r := suggestionRuntime(t)
			r.API = decisionAPI(func(context.Context, string, string, value.Map) (any, error) {
				t.Fatal("denied commit reached GitHub")
				return nil, nil
			})
			request := Request{ID: "denied", Invocation: config.Invocation{Skill: owner, Options: value.Map{"tasks": []any{value.Map{"skill": "dk-workflows:dk-pr-feedback-address"}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}, "permissions": value.Map{"push_commits": false}}}, Inputs: value.Map{"action": "suggestion-prepare", "head": strings.Repeat("a", 40), "comment_id": 4902140698, "source_hash": "reviewed", "reason": "Assessed current code.", "message": "Fix tuple", "validation": "ci"}}
			if _, err := r.Engine.Execute(context.Background(), request); err == nil || !strings.Contains(err.Error(), "push_commits") {
				t.Fatal("owner permission override was lost", err)
			}
		})
	}
}

type workflowFinding struct {
	state  value.Map
	writes int
	cancel context.CancelFunc
}

func (w *workflowFinding) Inspect(context.Context, github.Pull, github.Suggestion) (value.Map, error) {
	return value.Clone(w.state).(value.Map), nil
}
func (w *workflowFinding) Dismiss(ctx context.Context, _ github.Pull, _ github.Suggestion, _ value.Map, reason, note string) error {
	w.writes++
	w.state["is_dismissed"] = true
	w.state["dismissal_reason"] = reason
	w.state["dismissed_by"] = "user7"
	if w.cancel != nil {
		w.cancel()
		return ctx.Err()
	}
	return nil
}
func dismissalWorkflow(t *testing.T) (*Runtime, Request) {
	t.Helper()
	r := suggestionRuntime(t)
	api := r.API
	r.API = decisionAPI(func(ctx context.Context, method, path string, input value.Map) (any, error) {
		if path == "user" {
			return value.Map{"id": 7, "login": "user7"}, nil
		}
		if strings.Contains(path, "check-runs") {
			t.Fatal("dismissal ran CI")
		}
		return api.Call(ctx, method, path, input)
	})
	r.Web = &workflowFinding{state: value.Map{"automated_id": "255328639", "source": "code_quality", "is_dismissed": false, "viewer_can_dismiss": true, "dismissal_options": []any{"WONT_FIX"}, "actor": value.Map{"id": 7, "login": "user7"}}}
	path, err := r.Engine.Config.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(path, value.Map{"processes": value.Map{"pr-fix": value.Map{"permissions": value.Map{"dismiss_suggestions": true}}}}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := (publication.SuggestionPublisher{GitHubPublisher: publication.GitHubPublisher{API: r.API}}).InspectSuggestion(context.Background(), r.PR, 4902140698)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{ID: "dismiss", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-address"}, Inputs: value.Map{"action": "suggestion-prepare-dismiss", "comment_id": 4902140698, "source_hash": snapshot["source_hash"], "reason": "Current contract is intentional."}}
	return r, request
}
func TestStructuredDismissalDoesNotRunCommitCI(t *testing.T) {
	t.Parallel()
	r, request := dismissalWorkflow(t)
	out, err := r.Engine.Execute(context.Background(), request)
	if err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	operation := value.Obj(out.Report["suggestion"])["operation"]
	for _, action := range []string{"suggestion-dismiss", "suggestion-reconcile"} {
		request.Inputs = value.Map{"action": action, "operation": operation}
		out, err = r.Engine.Execute(context.Background(), request)
		if err != nil || !out.Complete || value.Obj(value.Obj(out.Report["suggestion"])["receipt"])["dismissed"] != true {
			t.Fatal(out, err)
		}
	}
	if r.Web.(*workflowFinding).writes != 1 {
		t.Fatal("dismissal resent")
	}
}

func TestSuggestionInspectionReentersRetainedController(t *testing.T) {
	t.Parallel()
	r := suggestionRuntime(t)
	ctx := context.Background()
	control, err := tasks.CreateWorkflow(ctx, r.Locations, tasks.ID(), "")
	if err != nil {
		t.Fatal(err)
	}
	r.Engine.Lifecycle = control
	request := Request{ID: "inspect", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-address"}, Inputs: value.Map{"action": "suggestion-inspect", "comment_id": 4902140698}}
	first, err := r.Engine.Execute(ctx, request)
	if err != nil || !first.Complete {
		t.Fatal(first, err)
	}
	if first.Historical || first.LiveCheck != "suggestion" {
		t.Fatal("suggestion readiness cached", first)
	}
	if err = control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	api := r.API
	r.API = decisionAPI(func(ctx context.Context, method, path string, input value.Map) (any, error) {
		raw, err := api.Call(ctx, method, path, input)
		if path == "repos/o/r/pulls/comments/4902140698" {
			value.Obj(raw)["body"] = "Edited recommendation."
		}
		return raw, err
	})
	second, err := r.Engine.Execute(ctx, request)
	if err != nil || !second.Complete || value.Obj(first.Report["suggestion"])["source_hash"] == value.Obj(second.Report["suggestion"])["source_hash"] {
		t.Fatal("returned cached source", first, second, err)
	}
}
func TestUnstructuredFeedbackKeepsRetainedNativeFreshness(t *testing.T) {
	t.Parallel()
	r := suggestionRuntime(t)
	ctx := context.Background()
	control, err := tasks.CreateWorkflow(ctx, r.Locations, tasks.ID(), "")
	if err != nil {
		t.Fatal(err)
	}
	r.Engine.Lifecycle = control
	r.Engine.BeforeLeaf, r.Engine.AfterLeaf = nil, nil
	fingerprint := "first"
	calls := 0
	r.Engine.Freshness = func(context.Context, Request) (tasks.Capture, error) {
		return tasks.Capture{Cacheable: true, Fingerprint: fingerprint}, nil
	}
	r.Engine.Worker = workerFunc(func(_ context.Context, request Request) (Outcome, error) {
		calls++
		return complete(request, value.Map{}), nil
	})
	request := Request{ID: "native", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-address"}}
	first, err := r.Engine.Execute(ctx, request)
	if err != nil || !first.Complete || calls != 1 {
		t.Fatal(first, err, calls)
	}
	if err = control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	fingerprint = "changed"
	if out, err := r.Engine.Execute(ctx, request); err == nil || out.Complete || calls != 1 {
		t.Fatal("native freshness bypassed", out, err, calls)
	}
}

func TestRetainedDismissalReconcilesInterruptionAndRechecksPermission(t *testing.T) {
	t.Parallel()
	r, request := dismissalWorkflow(t)
	request.Inputs["action"] = "suggestion-dismiss"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	control, err := tasks.CreateWorkflow(ctx, r.Locations, tasks.ID(), "")
	if err != nil {
		t.Fatal(err)
	}
	r.Engine.Lifecycle = control
	web := r.Web.(*workflowFinding)
	web.cancel = cancel
	first, err := r.Engine.Execute(ctx, request)
	if err == nil || first.Complete || web.writes != 1 {
		t.Fatal(first, err, web.writes)
	}
	ctx = context.Background()
	web.cancel = nil
	if err = control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := r.Engine.Execute(ctx, request)
	if err != nil || !second.Complete || web.writes != 1 || value.Obj(second.Report["suggestion"])["reused"] != true {
		t.Fatal("interruption was not reconciled", second, err, web.writes)
	}
	path, _ := r.Engine.Config.ScopePath("")
	if err = storage.Write(path, value.Map{}); err != nil {
		t.Fatal(err)
	}
	if err = control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	third, err := r.Engine.Execute(ctx, request)
	if err == nil || third.Complete || web.writes != 1 || !strings.Contains(err.Error(), "dismiss_suggestions") {
		t.Fatal("cached readiness bypassed permission", third, err, web.writes)
	}
}

func TestStandaloneSuggestionRetainsDevelopmentCIFailure(t *testing.T) {
	t.Parallel()
	x := newInitialFixture(t)
	if status, err := x.f.run(nil); err != nil || initialReport(status)["initial_publication_complete"] != true {
		t.Fatal(status, err)
	}
	x.f.iterationOptions = value.Map{}
	x.ci = func(head string) ([]any, []any, []any) { return fixtureRound(head, 1, false) }
	r := *x.f.last
	r.Workspace, r.Effects = nil, nil
	input := value.Map{"status": "verified", "receipt": value.Map{"commit": value.Obj(x.created["head"])["sha"]}}
	result, err := r.ValidateSuggestion(context.Background(), input)
	if err == nil || !strings.Contains(err.Error(), "CI requires current failure provenance") || result["validation_error"] != err.Error() ||
		value.Obj(result["validation_result"])["result"] != "failure" || !value.Equal(result["receipt"], input["receipt"]) {
		t.Fatal(result, err)
	}
}

func TestSuggestionCIInheritsPRPolicyAndValidation(t *testing.T) {
	t.Parallel()
	r := suggestionRuntime(t)
	parent := Request{ID: "feedback", policyRoot: "pr", policyOrigins: []string{"pr/0"},
		DecisionPolicies: policyFixture(t, r.Locations, r.Repository, "first.go", false),
		Validation:       &config.ValidationOptions{}, ValidationProfile: &config.ValidationProfile{BroadLocation: "ci"},
		Invocation: config.Invocation{Agent: value.Map{"provider": "codex"}}, Inputs: value.Map{"action": "suggestion-commit"},
		development: &developmentAuthority{}}
	check := suggestionCIRequest(parent, "abc")
	repair := ciChild(check, "repair", "implementation", "", nil)
	if check.development != parent.development || !value.Equal(check.Inputs, value.Map{"head": "abc"}) || check.Invocation.Skill != "dk-workflows:dk-ci" ||
		repair.DecisionPolicies != parent.DecisionPolicies || repair.Validation != parent.Validation || repair.ValidationProfile != parent.ValidationProfile ||
		repair.policyRoot != parent.policyRoot || len(repair.policyOrigins) == 0 || repair.policyOrigins[0] != "pr/0" || !value.Equal(repair.Invocation.Agent, parent.Invocation.Agent) {
		t.Fatal("suggestion CI lost the original authority or leaked action inputs", check, repair)
	}
}
