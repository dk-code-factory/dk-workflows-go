package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestIncomingHandoff(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"clean", "partial", "confirmed", "uncertain", "unverified", "forged", "disabled", "editing", "nested", "posting", "missing", "standalone"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			calls := 0
			e := reviewerEngine(t, workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
				calls++
				if mode == "partial" && r.Invocation.Skill == "test:second" {
					return Outcome{ID: r.ID}, errors.New("optional unavailable")
				}
				report := value.Map{"complete": true, "findings": []any{}}
				if r.Invocation.Skill == "" {
					rows := []any{}
					for _, raw := range value.List(value.Obj(r.Inputs["review_context"])["candidates"]) {
						status := "confirmed"
						if mode == "uncertain" {
							status = mode
						}
						rows = append(rows, value.Map{"id": value.Obj(raw)["id"], "status": status, "reason": "different output", "severity": "high", "references": []any{"file:8"}, "path": "file", "line": 8})
					}
					report["dispositions"] = rows
				} else if mode != "clean" {
					report["findings"] = []any{value.Map{"title": "result changed"}}
					report["dispositions"] = []any{value.Map{"status": "confirmed"}}
				}
				return Outcome{ID: r.ID, Report: report, Complete: true, NativeEvidence: value.Map{"id": r.ID}}, nil
			}))
			runtime := Runtime{Engine: &e}
			runtime.Bind()
			e.BeforeLeaf, e.AfterLeaf = nil, nil
			e.Handlers["dk-workflows:dk-ci"] = func(context.Context, Request) (Outcome, error) { return Outcome{}, errors.New("unexpected CI") }
			req := incomingRequest()
			req.Inputs = value.Map{"analysis_only": true}
			tasks := value.List(req.Invocation.Options["tasks"])
			switch mode {
			case "partial":
				value.Obj(value.Obj(tasks[0])["options"])["reviewers"] = []any{"test:first", value.Map{"skill": "test:second", "required": false}}
			case "posting":
				req.Inputs = value.Map{}
			case "nested":
				value.Obj(value.Obj(tasks[0])["options"])["reviewers"] = []any{"dk-workflows:dk-pr-feedback-address"}
			case "editing":
				tasks = append(tasks, value.Map{"instructions": "patch", "role": "implementation"})
			case "disabled":
				req.Inputs = value.Map{}
				req.Invocation.Options["permissions"] = value.Map{"post_review": false}
			case "unverified":
				tasks = tasks[:1]
			case "forged":
				req.Inputs["publication"] = value.Map{"kind": "merge-pr"}
			case "missing":
				tasks = nil
			case "standalone":
				req.Invocation = config.Invocation{Skill: postReviewSkill}
			}
			req.Invocation.Options = value.Merge(req.Invocation.Options, value.Map{"tasks": append(tasks, postReviewSkill), "finalizers": []any{publishSkill}})
			out, err := e.Execute(t.Context(), req)
			switch mode {
			case "confirmed", "uncertain", "disabled", "clean", "partial":
				if err != nil || !out.Complete {
					t.Fatal(err, out)
				}
				post := out.Report["tasks"].([]Outcome)[2].Report
				if mode == "partial" {
					if calls != 3 || post["partial"] != true || len(value.List(post["confirmed"])) != 1 {
						t.Fatal(post, calls)
					}
				} else if mode == "clean" {
					if calls != 2 || post["publication"] != "no_findings" {
						t.Fatal(post, calls)
					}
				} else if calls != 3 || post["publication"] != "withheld" || len(value.List(post["confirmed"]))+len(value.List(post["uncertain"])) != 2 {
					t.Fatal(post, calls)
				}
			default:
				if err == nil || out.Complete || (mode == "editing" || mode == "nested") && calls != 0 {
					t.Fatal(err, out, calls)
				}
			}
		})
	}
}

func TestIncomingDefaultPlan(t *testing.T) {
	t.Parallel()
	e := reviewerEngine(t, workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		if r.Role != "reviewer" || r.Invocation.Skill != "test:ordinary" && r.Invocation.Skill != config.Simplifier {
			return Outcome{}, errors.New("unexpected native work")
		}
		return complete(r, value.Map{}), nil
	}))
	runtime := Runtime{Engine: &e}
	runtime.Bind()
	e.BeforeLeaf, e.AfterLeaf = nil, nil
	req := Request{ID: "incoming", Invocation: config.Invocation{Skill: incomingOwner, Required: true}, Inputs: value.Map{"analysis_only": true}}
	if err := e.Preflight(req); err != nil {
		t.Fatal(err)
	}
	path, err := e.Config.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-pr-reviewers-run": value.Map{"options": value.Map{"reviewers": []any{"test:ordinary"}}}}}); err != nil {
		t.Fatal(err)
	}
	for _, skill := range []string{incomingProvider, "dk-workflows:dk-pr-feedback-read", "dk-workflows:dk-ci"} {
		e.Handlers[skill] = func(_ context.Context, r Request) (Outcome, error) { return complete(r, value.Map{}), nil }
	}
	out, err := e.Execute(t.Context(), req)
	if err != nil || !out.Complete {
		t.Fatal(err, out)
	}
	rows := out.Report["tasks"].([]Outcome)
	if len(rows) != 9 || rows[4].Report["verification"] != "not_applicable" || rows[5].Report["publication"] != "no_findings" || rows[6].Report["fork_ci"] != "analysis_only" || rows[8].Report["publication"] != "analysis_only" {
		t.Fatal(rows)
	}
}

func TestIncomingExternalConflict(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"finding", "missing capability"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, service, _ := newExternalReviewFixture(t, mode, false, false)
			original := f.requestOverride
			f.requestOverride = func(r Request) Request {
				runner := original(r)
				r.Invocation.Skill = incomingOwner
				r.Invocation.Options = value.Map{"tasks": []any{value.Map{"skill": runner.Invocation.Skill, "options": runner.Invocation.Options}, value.Map{"instructions": incomingVerification}, postReviewSkill}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}}
				r.Inputs = value.Map{"analysis_only": true}
				return r
			}
			configure := f.configure
			f.configure = func(e *Engine, w *ManagedWorker) {
				configure(e, w)
				rt := Runtime{Engine: e, Repository: e.Repository, Locations: f.loc}
				e.Handlers = map[string]Handler{postReviewSkill: rt.publishPR}
				w.Worker = workerFunc(func(_ context.Context, r Request) (Outcome, error) {
					report := completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{"answer"}})
					switch r.Invocation.Skill {
					case config.Simplifier:
						report["findings"] = []any{value.Map{"title": "Keep the existing fallback"}}
					case "":
						candidates := value.List(value.Obj(r.Inputs["review_context"])["candidates"])
						if len(candidates) != 2 {
							return Outcome{}, errors.New("expected both opinions")
						}
						rows := []any{}
						for i, raw := range candidates {
							row := value.Map{"id": value.Obj(raw)["id"], "status": "rejected", "reason": "existing behavior", "references": []any{"answer:1"}, "severity": "medium"}
							if i == 0 {
								row["status"], row["path"], row["line"] = "confirmed", "answer", 1
							}
							rows = append(rows, row)
						}
						report["dispositions"] = rows
					default:
						return Outcome{}, errors.New("external reviewer was delegated to native worker")
					}
					raw, _ := value.Canonical(report)
					return Outcome{ID: r.ID, Complete: true, Report: report, Original: raw, Evidence: r.ID, NativeReceipt: value.Map{"taskId": r.ID, "text": string(raw), "cost": value.Map{"status": "completed"}}}, nil
				})
			}
			out, err := f.run(tasks.Continuation{})
			starts, _ := service.count()
			if mode == "missing capability" {
				if err == nil || out.Complete || starts != 0 {
					t.Fatal(err, starts)
				}
				return
			}
			if err != nil || !out.Complete || starts != 1 {
				t.Fatal(err, starts, out)
			}
			findings := value.List(out.Report["findings"])
			if len(findings) != 1 || value.Obj(findings[0])["title"] != "Unclear fallback" {
				t.Fatal(findings)
			}
		})
	}
}
