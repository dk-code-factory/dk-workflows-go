package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestIncomingAlternativesHistory(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"reopen", "fix", "agreement conflict", "direct", "issue", "manual", "manual stale", "request drift", "legacy alias", "interrupted", "body drift", "discussion drift", "mismatch"} {
		t.Run(mode, func(t *testing.T) { t.Parallel(); testIncomingAlternatives(t, mode) })
	}
}
func testIncomingAlternatives(t *testing.T, mode string) {
	t.Helper()
	var stages []string
	conflict := mode == "agreement conflict"
	fix := mode == "fix" || conflict
	const condition = "Preserve the original API except for private helpers."
	const reason = "Removing the public API conflicts with the assignment."
	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "--no-gpg-sign", "-qm", "base")
	head := git("rev-parse", "HEAD")
	loc := storage.Locations{Home: t.TempDir()}
	repo, pr := "github.com/o/r", "https://github.com/o/r/pull/1"
	resumed := false
	api := decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		switch {
		case path == "repos/o/r/pulls/1":
			body := "original"
			if mode == "body drift" && len(stages) > 0 || mode == "manual stale" && resumed {
				body = "updated"
			}
			return value.Map{"body": body, "number": 1, "html_url": pr, "state": "open", "draft": false, "merged": false, "user": value.Map{"id": 7}, "head": value.Map{"sha": head, "ref": "topic", "repo": value.Map{"id": 2, "full_name": "guest/r"}}, "base": value.Map{"sha": head, "ref": "main", "repo": value.Map{"id": 1, "full_name": "o/r"}}}, nil
		case strings.Contains(path, "/git/ref/heads/"):
			return value.Map{"object": value.Map{"sha": head}}, nil
		case path == "graphql":
			return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": pr, "headRefOid": head, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false, "endCursor": nil}}}}}}, nil
		case mode == "discussion drift" && len(stages) > 0 && strings.Contains(path, "/issues/1/comments?"):
			return []any{value.Map{"id": 4, "body": "new feedback", "user": value.Map{"id": 7, "login": "author"}}}, nil
		case strings.Contains(path, "/comments?") || strings.Contains(path, "/reviews?"):
			return []any{}, nil
		}
		return nil, fmt.Errorf("unexpected %s %s", method, path)
	})
	manualID := tasks.ID()
	manualPath := dir + "/request.json"
	if mode == "manual" || mode == "manual stale" || mode == "request drift" {
		if err := storage.Write(manualPath, value.Map{"origin": "user", "id": manualID, "source": "request", "instruction": "Assess this change", "skill": manualProvider}); err != nil {
			t.Fatal(err)
		}
	}
	for attempt := range 2 {
		resumed = attempt > 0
		run := tasks.ID()
		store, err := tasks.New(loc, repo, pr, dir)
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Config: config.Loader{Locations: loc}, Repository: repo}
		e.Lifecycle, err = tasks.CreateWorkflow(ctx, loc, run, dir)
		if err != nil {
			t.Fatal(err)
		}
		runtime := Runtime{Engine: e, Directory: dir, Repository: repo, PR: pr, API: api, Locations: loc}
		runtime.Bind()
		e.BeforeLeaf, e.AfterLeaf = nil, nil
		leaf := LeafDefinition{Store: store, Config: e.Config, Repository: repo, Directory: dir, ReadOnly: true, Execution: func(Request) (value.Map, error) {
			return value.Map{"provider": "codex", "model": "test", "contract": "fixture"}, nil
		}}
		worker := workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			stage := value.String(r.assessedTask["stage"])
			if fix && stage == "" {
				stage = "reconciliation"
			} else {
				if fix && !r.hasControllerEvidence(decisionHandoffField) {
					return Outcome{}, fmt.Errorf("missing constraints before comparison")
				}
				if !strings.Contains(r.Invocation.Instructions, agreementInstructions) {
					return Outcome{}, fmt.Errorf("missing agreement contract")
				}
				if conflict {
					decisions := value.List(value.Obj(r.Inputs[decisionHandoffField])["decisions"])
					if len(decisions) != 1 || value.Obj(decisions[0])["scope"] != "except for private helpers" {
						return Outcome{}, fmt.Errorf("lost scoped agreement")
					}
				}
				stages = append(stages, stage)
			}
			if mode == "request drift" {
				if err := storage.Write(manualPath, value.Map{"id": manualID}); err != nil {
					return Outcome{}, err
				}
			}
			if mode == "interrupted" {
				return Outcome{Accepted: true}, fmt.Errorf("native provider interrupted")
			}
			report := value.Map{"complete": true, "evidence": []any{"tree"}, "findings": []any{}, "reason": "consistent"}
			switch stage {
			case "reconciliation":
				report["decisions"], report["open_questions"] = []any{}, []any{}
				if conflict {
					switch {
					case r.Inputs["language_contract"] != nil:
						report["decisions"], report["changed"] = r.Inputs["decisions"], false
					case strings.Contains(r.ID, "decisions-selection"):
						comparison := value.List(value.Obj(r.Inputs["prior_context"])["comparison"])
						if len(comparison) != 1 {
							return Outcome{}, fmt.Errorf("missing comparison")
						}
						prior := value.Obj(value.Obj(value.Obj(comparison[0])["report"])["design_context"])
						if value.Obj(prior["alignment"])["reason"] != reason {
							return Outcome{}, fmt.Errorf("lost alignment conflict: %v", prior)
						}
						report["open_questions"] = []any{"Does the exception also cover the public API?"}
					default:
						report["decisions"] = []any{value.Map{"choice": "Preserve the original API.", "scope": "except for private helpers", "disposition": "conditional", "sources": []any{value.Map{"source": "assignment", "quote": condition}}}}
					}
				}
				if strings.Contains(r.ID, "decisions-selection") && len(value.List(value.Obj(r.Inputs["prior_context"])["comparison"])) != 1 {
					return Outcome{}, fmt.Errorf("missing selection evidence")
				}
			case "assessment":
				policy := value.Obj(value.Obj(r.Inputs["review_context"])["policy"])
				if len(policy) != 3 || policy["scoring"] == nil || policy["selection"] != nil {
					return Outcome{}, fmt.Errorf("assessment received unrelated settings")
				}
				report = value.Merge(report, value.Map{"purpose": "Add API", "scope": "API", "rationale": "new behavior", "work_type": "feature", "mandatory_constraints": []any{}, "rubrics": []any{value.Map{"id": "api", "scope": "API", "rationale": "quality", "evidence": []any{"tree"}, "work_type": "feature", "weights": value.Map{"quality": 100}, "anchors": value.Map{"quality": value.Map{"0": "unsupported", "50": "partial", "100": "proven"}}}}})
			case "inventory":
				report["coverage"], report["decisions"] = "entire branch", []any{}
			case "interactions":
				report["compatible"] = true
			case "alignment":
				report["alignment"] = "aligned"
				if conflict {
					report["reason"] = reason
				}
				if mode == "mismatch" {
					report["alignment"] = "mismatch"
					report["required_changes"] = "change api"
				}
			case "verification":
				report["disposition"] = "confirmed"
				report["required_changes"] = "change api"
			default:
				return Outcome{}, fmt.Errorf("unexpected %s", stage)
			}
			checks := []any{}
			for _, raw := range value.List(r.Checklist["items"]) {
				checks = append(checks, value.Map{"id": value.Obj(raw)["id"], "status": "completed", "evidence": []any{"tree"}})
			}
			report["checklist"] = checks
			original, err := value.Canonical(report)
			if err != nil {
				return Outcome{}, err
			}
			return recordManagedFixture(t, store, r, Outcome{ID: r.ID, Complete: true, Evidence: stage, Original: original, NativeReceipt: value.Map{"taskId": stage, "text": string(original), "cost": value.Map{"status": "completed"}}, Report: report}), nil
		})
		e.Worker = &ManagedWorker{Store: store, Spec: leaf.Spec, Worker: worker, Start: tasks.StartOptions{Run: run, Cycle: "one"}}
		req := Request{ID: run, Invocation: config.Invocation{Skill: incomingOwner, Required: true, Options: value.Map{"tasks": []any{}, "finalizers": []any{}, "simplification": value.Map{"enabled": false}}}}
		switch mode {
		case "agreement conflict":
			req.Invocation.Instructions = condition
			fallthrough
		case "fix":
			req.Invocation.Skill = fixOwner
		case "direct":
			req.Invocation = config.Invocation{Skill: incomingProvider, Required: true}
		case "issue":
			req.Invocation = config.Invocation{Skill: issueProvider, Required: true}
		case "legacy alias":
			req.Invocation = config.Invocation{Skill: legacyProvider, Required: true}
		case "manual", "manual stale", "request drift":
			req.ID = manualID
			req.Invocation = config.Invocation{Skill: manualProvider, Required: true, Instructions: "Assess this change"}
			req.Inputs = value.Map{"alternatives_request": manualPath}
		}
		out, err := e.Execute(ctx, req)
		if conflict {
			if err == nil || !strings.Contains(err.Error(), errDecisionQuestions.Error()) || out.Complete || len(stages) != 4 {
				t.Fatal(stages, err, out)
			}
			continue
		}
		if mode == "manual stale" && resumed {
			if err == nil || out.Complete || !strings.Contains(err.Error(), "alignment_blocked") || len(stages) != 4 {
				t.Fatal(stages, err, out)
			}
			return
		}
		if mode == "interrupted" {
			if err == nil || out.Complete || len(stages) != 1 {
				t.Fatal(stages, err)
			}
			snapshot, err := store.AssessedStages(incomingOwner)
			if err != nil || value.Obj(value.Obj(snapshot["stages"])["assessment"])["problem"] == nil {
				t.Fatal(snapshot, err)
			}
			continue
		}
		if mode == "request drift" || mode == "body drift" || mode == "discussion drift" || mode == "mismatch" {
			want := map[string]string{"request drift": "manual alternatives request changed", "body drift": "PR changed during assessment", "discussion drift": "discussion changed during assessment", "mismatch": "mismatch_verified"}[mode]
			if err == nil || out.Complete || !strings.Contains(err.Error(), want) {
				t.Fatal(mode, stages, err)
			}
			return
		}
		if err != nil || !out.Complete {
			t.Fatal(stages, err, out)
		}
	}
	if mode != "interrupted" && strings.Join(stages, ",") != "assessment,inventory,interactions,alignment" {
		t.Fatal(stages)
	}
}
