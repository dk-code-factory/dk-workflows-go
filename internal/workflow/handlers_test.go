package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func handlerPull(head string) value.Map {
	return value.Map{"state": "open", "draft": true, "merged": false, "number": 1, "html_url": "https://github.com/o/r/pull/1", "user": value.Map{"id": 1}, "head": value.Map{"sha": head, "ref": "topic", "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": strings.Repeat("b", 40), "ref": "main", "repo": value.Map{"full_name": "o/r"}}}
}

func TestOwnershipRoutingPreservesWorkflowAncestors(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	engine := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}
	accounts := 0
	r := Runtime{Engine: engine, Repository: engine.Repository, PR: "https://github.com/o/r/pull/1", API: decisionAPI(func(_ context.Context, _, path string, _ value.Map) (any, error) {
		switch path {
		case "repos/o/r/pulls/1":
			return handlerPull(strings.Repeat("a", 40)), nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": strings.Repeat("a", 40)}}, nil
		case "user":
			accounts++
			if accounts > 1 {
				return nil, fmt.Errorf("routing repeated before recursion rejection")
			}
			return value.Map{"id": 1}, nil
		default:
			return nil, fmt.Errorf("unexpected API path %s", path)
		}
	})}
	r.Bind()
	fix := value.Map{"skill": "dk-workflows:dk-pr-fix", "options": value.Map{"tasks": []any{value.Map{"skill": "dk-workflows:dk-pr-iter"}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}
	request := Request{ID: "route", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-iter", Options: value.Map{"routes": value.Map{"own_pr": fix}}}}
	out, err := engine.Execute(context.Background(), request)
	if err == nil || !strings.Contains(err.Error(), "recursive workflow invocation") || out.Complete || accounts != 1 {
		t.Fatal(out, err, accounts)
	}
}

func TestWaitCIReportsExpiredRetainedObservationAsTimeout(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	pr := "https://github.com/o/r/pull/1"
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	old, err := ci.Open(loc, dir, pr, head, ci.Options{Timeout: time.Second, Clock: func() time.Time { return time.Now().Add(-time.Hour) }})
	if err != nil {
		t.Fatal(err)
	}
	old.Close()
	engine := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}
	r := Runtime{Engine: engine, Locations: loc, Directory: dir, Repository: engine.Repository, PR: pr, API: decisionAPI(func(_ context.Context, _, path string, _ value.Map) (any, error) {
		switch {
		case path == "repos/o/r/pulls/1":
			return handlerPull(head), nil
		case path == "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case path == "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case strings.Contains(path, "/check-runs?"):
			return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 1, "head_sha": head, "name": "test", "status": "in_progress"}}}, nil
		case strings.Contains(path, "/status?"):
			return value.Map{"total_count": 0, "statuses": []any{}}, nil
		default:
			return nil, fmt.Errorf("unexpected API path %s", path)
		}
	})}
	request := Request{ID: "ci", Invocation: config.Invocation{Skill: "dk-workflows:dk-ci", Options: value.Map{"max_pending_extensions": 0}}}
	out, err := r.waitCI(context.Background(), request)
	if err == nil || err.Error() != "CI observation timed out" || out.Complete || out.Report["result"] != "timeout" || out.Report["raw_result"] != "pending" || out.Report["last_state"] != "pending" || len(value.List(out.Report["pending_checks"])) != 1 || value.Obj(out.Report["observation"])["remaining_seconds"] == nil {
		t.Fatal(out, err)
	}
}

func TestParallelPlansKeepRoutedAncestorsImmutable(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	engine := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r", Concurrency: 2}
	reviewers := value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{}}}
	review := value.Map{"skill": "dk-workflows:dk-pr-review", "options": value.Map{"tasks": []any{value.Map{"parallel": []any{reviewers, reviewers}}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}
	request := Request{ID: "parallel-route", Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-fix", Options: value.Map{"tasks": []any{review}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}}
	backing := []string{"dk-workflows:dk-pr-iter", "untouched-one", "untouched-two", "untouched-three"}
	before := strings.Join(backing, "/")
	ctx := context.WithValue(context.Background(), invocationAncestorsKey{}, backing[:1])
	out, err := engine.Execute(ctx, request)
	if err != nil || !out.Complete || strings.Join(backing, "/") != before {
		t.Fatal("parallel plans modified the routed ancestry backing array", out, err, backing)
	}
}

func TestCodingRoleRechecksDevelopmentGate(t *testing.T) {
	t.Parallel()
	r := &Runtime{Engine: &Engine{DevelopmentGate: func(context.Context, Request) error {
		return fmt.Errorf("changed governing requirements")
	}}}
	request := Request{Role: "coding"}
	if _, err := r.RefreshConsumedContext(context.Background(), request); err == nil || !strings.Contains(err.Error(), "changed governing") {
		t.Fatal(err)
	}
	if out, err := r.afterStageLeaf(context.Background(), request, complete(request, nil)); err == nil || out.Complete || !strings.Contains(err.Error(), "changed governing") {
		t.Fatal(out, err)
	}
}

func TestConfigurationFailureNeverReportsComplete(t *testing.T) {
	t.Parallel()
	r := suggestionRuntime(t)
	req := Request{ID: "settings", Inputs: value.Map{"action": "set", "scope": "user", "skill": config.RepoDecisions, "expected": "wrong"}}
	out, err := r.configuration(context.Background(), req)
	if err == nil || out.Complete || out.Report["complete"] != false {
		t.Fatal(out, err)
	}
}

func TestFeedbackRejectsLifecycleChangesDuringPagination(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"base", "head ref", "draft", "merged", "body"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			r := suggestionRuntime(t)
			api := r.API
			paginated := false
			r.API = decisionAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
				switch {
				case strings.Contains(path, "/comments?"), strings.Contains(path, "/reviews?"):
					paginated = true
					return []any{}, nil
				case path == "graphql":
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": r.PR, "headRefOid": strings.Repeat("a", 40), "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
				case path == "repos/o/r/pulls/1" && paginated:
					p := handlerPull(strings.Repeat("a", 40))
					switch change {
					case "body":
						p["body"] = "Deferred work changed"
					case "base":
						value.Obj(p["base"])["sha"] = strings.Repeat("c", 40)
					case "head ref":
						value.Obj(p["head"])["ref"] = "different"
					case "draft":
						p["draft"] = false
					case "merged":
						p["merged"], p["state"] = true, "closed"
					}
					return p, nil
				}
				return api.Call(ctx, method, path, body)
			})
			out, err := r.feedback(context.Background(), Request{ID: "feedback"})
			want := map[string]string{"base": "base_changed", "head ref": "pr_identity_changed", "draft": "draft_changed", "merged": "pr_merged", "body": "PR description"}[change]
			if err == nil || !strings.Contains(err.Error(), want) || out.Complete {
				t.Fatal(change, out, err)
			}
		})
	}
}

func TestCISuccessRevalidation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"success", "changed check", "head changed", "early head change", "cancelled", "skipped", "managed skipped"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			loc := storage.Locations{Home: t.TempDir()}
			const repo = "github.com/o/r"
			r := Runtime{Locations: loc, Directory: t.TempDir(), Repository: repo, PR: "https://github.com/o/r/pull/1", Engine: &Engine{Config: config.Loader{Locations: loc}, Repository: repo}}
			head := strings.Repeat("a", 40)
			current := head
			checks := 0
			r.API = decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" {
					t.Fatal(method, path)
				}
				switch {
				case path == "repos/o/r/pulls/1":
					return handlerPull(current), nil
				case path == "repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
				case path == "repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": current}}, nil
				case strings.Contains(path, "/check-runs?"):
					checks++
					if checks == 1 && mode == "early head change" {
						current = strings.Repeat("c", 40)
					}
					id := 1
					if checks == 2 {
						switch mode {
						case "changed check":
							id = 2
						case "head changed":
							current = strings.Repeat("c", 40)
						case "cancelled":
							cancel()
						}
					}
					conclusion := "success"
					if strings.Contains(mode, "skipped") {
						conclusion = "skipped"
					}
					return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": id, "name": "unit", "head_sha": head, "status": "completed", "conclusion": conclusion}}}, nil
				case strings.Contains(path, "/status?"):
					return value.Map{"total_count": 0, "statuses": []any{}}, nil
				}
				t.Fatal(path)
				return nil, nil
			})
			if mode == "managed skipped" {
				out, err := r.pollCI(ctx, Request{ID: "managed", Invocation: config.Invocation{Skill: "dk-workflows:dk-ci"}}, false, "", nil)
				if err == nil || out.Complete || checks != 2 {
					t.Fatal(out, err, checks)
				}
				return
			}
			got, err := r.WaitCI(ctx, head, "", nil, false, nil)
			if mode == "early head change" {
				if checks != 1 || err == nil || got["result"] != "head_changed" || got["actual_head"] != current {
					t.Fatal(got, err, checks)
				}
				return
			}
			if checks != 2 || got["raw_result"] != "success" || got["classification"] == nil {
				t.Fatal(got, err, checks)
			}
			switch mode {
			case "success", "skipped":
				if err != nil || got["result"] != "success" || mode == "skipped" && got["ready"] != false {
					t.Fatal(got, err)
				}
			case "head changed":
				if err == nil || got["result"] != "head_changed" || got["actual_head"] != current {
					t.Fatal(got, err)
				}
			default:
				if err == nil || got["result"] != "failure" || len(value.List(got["blockers"])) == 0 {
					t.Fatal(got, err)
				}
			}
		})
	}
}

func TestManagedCIObservationInputs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	head := strings.Repeat("a", 40)
	repo := "github.com/o/r"
	reads := 0
	r := Runtime{Locations: loc, Directory: t.TempDir(), Engine: &Engine{Config: config.Loader{Locations: loc}, Repository: repo}, Repository: repo, PR: "https://github.com/o/r/pull/1"}
	r.API = decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		reads++
		if method != "GET" {
			t.Fatal(method)
		}
		switch path {
		case "repos/o/r/pulls/1":
			return handlerPull(head), nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		}
		t.Fatal(path)
		return nil, nil
	})
	req := Request{ID: "ci", Invocation: config.Invocation{Skill: "dk-workflows:dk-ci"}}
	for _, inputs := range []value.Map{{"flake_options": false}, {"flake_options": value.Map{"max_issues": 0}}, {"retry_denied": "yes"}, {"rerun_operation": " "}} {
		req.Inputs = inputs
		if out, err := r.observeCI(ctx, req); err == nil || out.Complete || reads != 0 {
			t.Fatal(inputs, out, err, reads)
		}
	}
	j, err := r.publicationJournal()
	if err != nil {
		t.Fatal(err)
	}
	op, err := j.Prepare(ctx, "ci-rerun", r.PR, value.Map{"head": head}, value.Map{"head": head, "run_id": 10, "attempt": 1})
	if err != nil {
		t.Fatal(err)
	}
	req.Inputs = value.Map{"flake_options": value.Map{"max_issues": 1}, "retry_denied": true, "rerun_operation": op["operation"]}
	if out, err := r.observeCI(ctx, req); err == nil || out.Complete || !strings.Contains(err.Error(), "verified new-head rerun receipt") || reads == 0 {
		t.Fatal(out, err, reads)
	}
}
