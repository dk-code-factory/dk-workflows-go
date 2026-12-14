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
	r := suggestionRuntime(t)
	if _, err := r.Engine.Execute(context.Background(), Request{ID: "ordinary", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-feedback-address"}}); err == nil || !strings.Contains(err.Error(), "native worker") {
		t.Fatal("ordinary feedback silently became a controller success", err)
	}
}

func TestSuggestionCommitPreservesOwningInvocationPermissions(t *testing.T) {
	for _, owner := range []string{"dk-workflows:dk-pr-fix", "dk-workflows:dk-pr-review"} {
		t.Run(owner, func(t *testing.T) {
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
}

func (w *workflowFinding) Inspect(context.Context, github.Pull, github.Suggestion) (value.Map, error) {
	return value.Clone(w.state).(value.Map), nil
}
func (w *workflowFinding) Dismiss(_ context.Context, _ github.Pull, _ github.Suggestion, _ value.Map, reason, note string) error {
	w.writes++
	w.state["is_dismissed"] = true
	w.state["dismissal_reason"] = reason
	w.state["dismissed_by"] = "user7"
	return nil
}
func TestStructuredDismissalDoesNotRunCommitCI(t *testing.T) {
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
