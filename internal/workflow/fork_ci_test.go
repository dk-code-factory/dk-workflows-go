package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestAutomaticForkCIApprovalAfterCleanReview(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"clean", "direct", "direct-invalid", "direct-denied", "direct-moved", "direct-no-gate", "direct-finding", "reference", "active-claim", "noop", "late-author", "late-description", "lost-listing", "late-gate", "new-target", "findings", "incomplete", "permission", "discussion", "source", "empty-review", "analysis-only", "withdrawn-policy", "behavior", "human-gate", "description"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dir := t.TempDir()
			git := func(args ...string) string {
				t.Helper()
				b, err := tasks.Git(ctx, dir, args...)
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(b))
			}
			git("init")
			git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "fixture")
			head := git("rev-parse", "HEAD")
			loc := storage.Locations{Home: t.TempDir()}
			engine := &Engine{Config: config.Loader{Locations: loc}, Repository: "github.com/o/r"}
			if mode == "behavior" {
				path, err := engine.Config.ScopePath("")
				if err != nil {
					t.Fatal(err)
				}
				if err := storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-plain-english": value.Map{"behavior": value.Map{"default": value.Map{"append": "Original reviewer instructions"}}}}}); err != nil {
					t.Fatal(err)
				}
			}
			r := &Runtime{Engine: engine, Repository: engine.Repository, PR: "https://github.com/o/r/pull/1", Directory: dir, Locations: loc}
			reviewed, sends, jobs, listings := 0, 0, 0, 0
			target := head
			fork, base := value.Map{"id": 2, "full_name": "guest/r"}, value.Map{"id": 1, "full_name": "o/r"}
			pull := func() value.Map {
				return value.Map{"number": 1, "html_url": r.PR, "state": "open", "draft": false, "merged": false, "user": value.Map{"id": 7}, "head": value.Map{"sha": head, "ref": "topic", "repo": fork}, "base": value.Map{"sha": head, "ref": "main", "repo": base}}
			}
			run := func() value.Map {
				status, conclusion := "completed", "action_required"
				if sends > 0 {
					status, conclusion = "in_progress", ""
				}
				return value.Map{"id": 42, "run_attempt": 1, "head_sha": head, "head_branch": "topic", "event": "pull_request", "repository": base, "head_repository": fork, "status": status, "conclusion": conclusion, "pull_requests": []any{}}
			}
			r.API = decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				switch {
				case path == "user":
					return value.Map{"id": 8}, nil
				case path == "repos/o/r/pulls/1":
					result := pull()
					if mode == "late-author" && listings >= 2 {
						result["user"] = value.Map{"id": 8}
					}
					if mode == "direct-moved" && listings > 0 {
						value.Obj(result["head"])["sha"] = strings.Repeat("f", 40)
					}
					if mode == "description" && reviewed > 0 || mode == "late-description" && listings >= 2 {
						result["body"] = "Changed review requirements"
					}
					return result, nil
				case path == "repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": target}}, nil
				case strings.Contains(path, "/git/ref/heads/"):
					return value.Map{"object": value.Map{"sha": head}}, nil
				case path == "graphql":
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": r.PR, "headRefOid": head, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false, "endCursor": nil}}}}}}, nil
				case strings.HasPrefix(path, "repos/o/r/pulls?state=open&head="):
					return []any{pull()}, nil
				case strings.Contains(path, "/check-runs?"):
					if mode != "direct" || sends != 1 {
						t.Fatal("CI observed before approval", mode, sends)
					}
					return value.Map{"total_count": 1, "check_runs": []any{value.Map{"id": 2, "name": "unit", "head_sha": head, "status": "completed", "conclusion": "success"}}}, nil
				case strings.Contains(path, "/status?"):
					return value.Map{"total_count": 0, "statuses": []any{}}, nil
				case strings.Contains(path, "actions/runs?"):
					listings++
					if mode == "lost-listing" && sends > 0 {
						return nil, errors.New("listing unavailable")
					}
					if mode == "reference" && listings <= 2 || mode == "noop" || mode == "late-author" || mode == "late-description" || mode == "late-gate" && listings == 1 {
						return value.Map{"total_count": 0, "workflow_runs": []any{}}, nil
					}
					return value.Map{"total_count": 1, "workflow_runs": []any{run()}}, nil
				case path == "repos/o/r/actions/runs/42":
					return run(), nil
				case strings.HasSuffix(path, "/approve") && method == "POST":
					sends++
					jobs = 1
					if mode == "new-target" {
						return nil, errors.New("lost response")
					}
					return nil, nil
				case strings.Contains(path, "/attempts/1/jobs?"):
					list := []any{}
					if jobs > 0 {
						list = append(list, value.Map{"id": 9})
					}
					return value.Map{"total_count": jobs, "jobs": list}, nil
				case strings.HasSuffix(path, "/pending_deployments"):
					return []any{}, nil
				case strings.Contains(path, "/comments?") || strings.Contains(path, "/reviews?"):
					if mode == "discussion" && reviewed > 0 && strings.Contains(path, "issues/") {
						return []any{value.Map{"id": 100, "body": "new feedback"}}, nil
					}
					return []any{}, nil
				}
				return nil, fmt.Errorf("unexpected %s %s", method, path)
			})
			r.Bind()
			// Native semantics are offline fixtures; the real controller still captures
			// the pinned source, complete discussion, setup, policy and selected plan.
			engine.BeforeLeaf, engine.AfterLeaf = nil, nil
			engine.Worker = workerFunc(func(_ context.Context, req Request) (Outcome, error) {
				reviewed++
				if mode == "behavior" {
					path, err := engine.Config.ScopePath("")
					if err != nil {
						t.Fatal(err)
					}
					if err := storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-plain-english": value.Map{"behavior": value.Map{"default": value.Map{"append": "Changed reviewer instructions"}}}}}); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "withdrawn-policy" {
					path, err := engine.Config.ScopePath("")
					if err != nil {
						t.Fatal(err)
					}
					if err := storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-pr-review": value.Map{"options": value.Map{"permissions": value.Map{"approve_fork_ci": false}}}}}); err != nil {
						t.Fatal(err)
					}
				}
				report := value.Map{"complete": true, "findings": []any{}, "blockers": []any{}}
				if mode == "findings" || mode == "direct-finding" {
					report["findings"] = []any{value.Map{"body": "real issue"}}
				}
				if mode == "incomplete" {
					return Outcome{}, errors.New("review interrupted")
				}
				if mode == "source" {
					if err := os.WriteFile(filepath.Join(dir, "unreviewed.go"), []byte("package changed\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return Outcome{ID: req.ID, Complete: true, Report: report}, nil
			})
			reviewers := []any{value.Map{"skill": "dk-workflows:dk-plain-english", "role": "reviewer"}}
			if mode == "empty-review" {
				reviewers = []any{}
			}
			request := Request{ID: tasks.ID(), Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-review", Options: value.Map{
				"tasks":        []any{value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": reviewers}}},
				"finalizers":   []any{value.Map{"skill": "dk-workflows:dk-ci-approve"}},
				"alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false},
			}}, Inputs: value.Map{}}
			if mode == "permission" {
				request.Invocation.Options["permissions"] = value.Map{"approve_fork_ci": false}
			}
			if mode == "analysis-only" {
				request.Inputs["analysis_only"] = true
			}
			if mode == "human-gate" {
				request.DecisionPolicies = policyFixture(t, loc, engine.Repository, "sensitive.go", false)
				request.Invocation.Instructions = "Ask me before editing sensitive behavior"
			}
			// Reentry must re-observe approvals while reusing unchanged native work.
			if mode == "clean" {
				control, err := tasks.CreateWorkflow(ctx, loc, request.ID, dir)
				if err != nil {
					t.Fatal(err)
				}
				engine.Lifecycle, engine.ExecutionIdentity = control, "fixture"
				engine.Freshness = func(context.Context, Request) (tasks.Capture, error) {
					return tasks.Capture{Fingerprint: "fixture", Cacheable: true}, nil
				}
			}
			bound := value.Map{"kind": "merge-pr", "analysis_only": false, "pr": r.PR, "head": head, "base": head, "review_options": request.Invocation.Options, "evidence": "not trusted"}
			if strings.HasPrefix(mode, "direct") {
				settings := request.Invocation.Options
				if mode == "direct-denied" {
					settings["permissions"] = value.Map{"approve_fork_ci": false}
				}
				if mode == "direct-no-gate" {
					settings["finalizers"] = []any{}
				}
				path, err := engine.Config.ScopePath("")
				if err != nil {
					t.Fatal(err)
				}
				if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{incomingOwner: value.Map{"options": settings}}}); err != nil {
					t.Fatal(err)
				}
				direct := Request{ID: request.ID, Invocation: config.Invocation{Skill: publishSkill, Instructions: "Merge reviewed PR"}, Inputs: value.Map{}}
				approved := value.Map{"head": head, "base": head, "target": head, "method": "squash", "authorize_merge": true}
				if mode == "direct-invalid" {
					approved["method"] = "invalid"
				}
				err = r.directMergeCI(ctx, direct, approved)
				if mode == "direct" {
					if err != nil || sends != 1 || reviewed != 1 {
						t.Fatal(err, sends, reviewed)
					}
					if err = r.directMergeCI(ctx, direct, approved); err != nil || sends != 1 || reviewed != 1 {
						t.Fatal("replayed approval", err, sends, reviewed)
					}
				} else if err == nil || sends != 0 {
					t.Fatal(mode, err, sends)
				}
				return
			}
			if mode == "reference" {
				testForkReference(t, r, bound)
				if sends != 0 {
					t.Fatal(sends)
				}
				return
			}
			if mode == "clean" {
				for _, action := range []string{"bridge", "snapshot"} {
					handoff, e := r.ForkHandoff(ctx, action, bound)
					if e != nil || handoff["action"] != "review" || handoff["ci_success"] != nil || len(value.List(handoff["eligible_runs"])) != 1 || sends != 0 || reviewed != 0 || action == "snapshot" && !value.Text(handoff["context_digest"]) {
						t.Fatal(handoff, e)
					}
				}
				for _, override := range []value.Map{{"evidence": false}, {"evidence": " "}, {"analysis_only": true}, {"base": strings.Repeat("d", 40)}, {"review_options": value.Map{"permissions": value.Map{"approve_fork_ci": false}}}} {
					if _, err := r.ForkHandoff(ctx, "bridge", value.Merge(bound, override)); err == nil {
						t.Fatal(override)
					}
				}
			}
			if mode == "active-claim" {
				store, err := tasks.New(loc, r.Repository, r.PR, dir)
				if err != nil {
					t.Fatal(err)
				}
				guidance := filepath.Join(t.TempDir(), "guide")
				if err = storage.Atomic(guidance, []byte("review")); err != nil {
					t.Fatal(err)
				}
				capture, err := tasks.CaptureSpec(ctx, value.Map{"repository": r.Repository, "pr": r.PR, "task": value.Map{"id": "pending", "instructions": "Review fixture"}, "skill": value.Map{"identity": "test:review", "resources": value.Map{"guide": guidance}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = store.Start(ctx, capture, tasks.StartOptions{Run: "other", Cycle: "other"}); err != nil {
					t.Fatal(err)
				}
			}
			out, err := engine.Execute(ctx, request)
			if mode == "active-claim" && (err == nil || !strings.Contains(err.Error(), "unfinished managed PR task")) {
				t.Fatal(out, err)
			}
			if mode == "lost-listing" {
				results := out.Report["tasks"].([]Outcome)
				last := results[len(results)-1].Report
				if err == nil || sends != 1 || last["status"] != "blocked" || last["noop"] != nil || len(value.List(last["operations"])) != 1 {
					t.Fatal(last, err, sends)
				}
				return
			}
			if mode == "noop" || mode == "clean" || mode == "new-target" {
				results := out.Report["tasks"].([]Outcome)
				last := results[len(results)-1].Report
				if last["pr"] != r.PR || last["head"] != head || last["ci_success"] != nil {
					t.Fatal(last, err)
				}
				if mode == "new-target" {
					if last["status"] != "blocked" || !value.Text(last["operation"]) || last["noop"] != nil {
						t.Fatal(last)
					}
				} else if last["status"] != "verified" || last["noop"] != (mode == "noop") || !value.Equal(last["eligible_runs_remaining"], 0) || len(value.List(last["operations"])) != sends {
					t.Fatal(last)
				}
				if mode == "noop" {
					if err != nil || !out.Complete || listings != 2 || sends != 0 {
						t.Fatal(out, err, listings, sends)
					}
					return
				}
			}
			if (mode == "late-gate" || mode == "late-author" || mode == "late-description") && (listings != 2 || sends != 0 || err == nil) {
				t.Fatal(listings, sends, err)
			}
			if mode == "clean" {
				result, e := r.ForkHandoff(ctx, "bridge", bound)
				if e != nil || result["action"] != "observe-ci" || result["ci_success"] != nil {
					t.Fatal(result, e)
				}
			}
			if mode == "new-target" {
				if err == nil || sends != 1 {
					t.Fatal("approval did not remain pending", out, err)
				}
				prior := listings
				handoff, e := r.ForkHandoff(ctx, "bridge", bound)
				if e != nil || handoff["action"] != "reconcile" || listings != prior || len(value.List(handoff["operations"])) != 1 {
					t.Fatal(handoff, e)
				}
				target = strings.Repeat("c", 40)
				evidence, err := r.beginIncomingReview(ctx, request)
				if err != nil {
					t.Fatal(err)
				}
				evidence.evidence = "new review"
				request.forkReview = evidence
				for range 2 {
					approval, err := r.approveForkCI(ctx, request)
					if err != nil || !value.Equal(approval.Report["approved_runs"], 0) || sends != 1 {
						t.Fatal("historical approval applied to current target", approval, err, sends)
					}
				}
				return
			}
			if mode == "analysis-only" {
				if err != nil || !out.Complete || sends != 0 || reviewed != 1 {
					t.Fatal(out, err, sends, reviewed)
				}
				return
			}
			if mode != "clean" {
				if err == nil || out.Complete || sends != 0 {
					t.Fatal("unsafe approval", mode, out, err, sends)
				}
				return
			}
			if err != nil || !out.Complete || sends != 1 || reviewed != 1 {
				t.Fatal(out, err, sends, reviewed)
			}
			original := value.MustDigest(dependencyReport(out))
			if err := engine.Lifecycle.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			reopened, err := tasks.OpenWorkflow(loc, request.ID, dir)
			if err != nil {
				t.Fatal(err)
			}
			freshEngine := *engine
			freshRuntime := *r
			freshRuntime.Engine = &freshEngine
			freshEngine.Lifecycle = reopened
			freshRuntime.Bind()
			freshEngine.BeforeLeaf, freshEngine.AfterLeaf = nil, nil
			out, err = freshEngine.Execute(ctx, request)
			if err != nil || !out.Complete || sends != 1 || reviewed != 1 || value.MustDigest(dependencyReport(out)) != original {
				t.Fatal("reentry lost approval evidence or replayed work", out, err, sends, reviewed)
			}
		})
	}
}

func TestForkCIRejectsCallerSuppliedReadiness(t *testing.T) {
	t.Parallel()
	r := &Runtime{}
	out, err := r.approveForkCI(context.Background(), Request{Inputs: value.Map{"complete": true, "findings": []any{}, "review_ready": true}})
	if err == nil || out.Complete {
		t.Fatal(out, err)
	}
}
