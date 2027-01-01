package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionQuestionResume(t *testing.T) {
	t.Parallel()
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint(changed), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newFinalizerProofFixture(t)
			r := f.runtime
			r.PR = value.String(f.worker.Store.Subject["pr"])
			head := strings.Repeat("a", 40)
			pull := handlerPull(head)
			pull["number"], pull["html_url"], pull["body"] = 9, r.PR, "Compatibility question"
			r.API = decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				switch {
				case path == "repos/o/r/pulls/9":
					return value.Clone(pull), nil
				case path == "repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": head}}, nil
				case path == "repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
				case strings.Contains(path, "/comments?") || strings.Contains(path, "/reviews?"):
					return []any{}, nil
				case path == "graphql":
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": r.PR, "headRefOid": head, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
				}
				return nil, fmt.Errorf("unexpected %s %s", method, path)
			})
			const excerpt = "Retain the API."
			f.inspect = func(child Request, report value.Map) {
				if child.Inputs["pass"] != nil {
					report["decisions"] = child.Inputs["decisions"]
					report["open_questions"] = []any{}
					report["changed"] = false
					return
				}
				report["open_questions"] = []any{"Which API should survive?"}
				report["decisions"] = []any{}
				for key, raw := range value.Obj(value.Obj(child.Inputs["discussion"])["sources"]) {
					if strings.HasPrefix(key, "answer:") || strings.HasPrefix(key, "retained:") {
						if value.Obj(raw)["body"] != excerpt {
							t.Error("unrelated text was forwarded")
						}
						report["open_questions"] = []any{}
						report["decisions"] = []any{value.Map{"choice": "Keep the public API.", "scope": "client", "disposition": "settled", "sources": []any{value.Map{"source": key, "quote": excerpt}, value.Map{"source": "pr", "quote": "Compatibility question"}}}}
					}
				}
			}
			r.Bind()
			r.Engine.BeforeLeaf, r.Engine.AfterLeaf = nil, nil
			runner := func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
				control, err := tasks.OpenWorkflow(r.Locations, id, r.Directory)
				if err != nil {
					return nil, err
				}
				r.Engine.Lifecycle = control
				out, err := r.Engine.Execute(ctx, Request{ID: id, Invocation: config.Invocation{Skill: in.Skill, Instructions: in.Request}})
				return value.Obj(value.Clone(out)), err
			}
			m, err := plugin.New(ctx, r.Locations, runner)
			if err != nil {
				t.Fatal(err)
			}
			run, err := m.Start(ctx, plugin.Input{Skill: prDecisionSkill, Request: "Reconcile compatibility", Directory: r.Directory, PR: r.PR})
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(run["id"])
			row, err := m.Wait(ctx, id, 15*time.Second)
			finalClose(t, m)
			questions := value.List(row["pr_decision_questions"])
			if err != nil || row["state"] != "blocked" || len(questions) != 1 {
				t.Fatal(err, row)
			}
			q := value.Obj(questions[0])
			a := policies.Answer{Question: value.String(q["question"]), Governing: value.String(q["governing"]), Statement: excerpt + " Separate comment.", Interpretation: excerpt}
			m, err = plugin.New(ctx, r.Locations, runner)
			if err != nil {
				t.Fatal(err)
			}
			defer finalClose(t, m)
			for i := 0; i < 3; i++ {
				bad := a
				switch i {
				case 0:
					bad.Permit = true
				case 1:
					bad.Governing = "wrong"
				case 2:
					bad.Statement = "unrelated"
				}
				if _, err := m.Answer(ctx, id, bad); err == nil {
					t.Fatal("bad answer accepted", i)
				}
			}
			for range 2 {
				if _, err := m.Answer(ctx, id, a); err != nil {
					t.Fatal(err)
				}
			}
			a.Interpretation = "Separate comment."
			if _, err := m.Answer(ctx, id, a); err == nil {
				t.Fatal("overwrote answer")
			}
			if changed {
				pull["body"] = "Different question"
			}
			if _, err := m.Resume(ctx, id, tasks.Continuation{Retry: true}); err != nil {
				t.Fatal(err)
			}
			row, err = m.Wait(ctx, id, 15*time.Second)
			if err != nil || !changed && row["state"] != "succeeded" || changed && (row["state"] != "blocked" || len(value.List(row["pr_decision_questions"])) != 1) {
				t.Fatal(err, row)
			}
			if !changed {
				for _, drift := range []bool{false, true} {
					if drift {
						pull["body"] = "Edited question"
					}
					next, err := m.Start(ctx, plugin.Input{Skill: prDecisionSkill, Request: "Check again", Directory: r.Directory, PR: r.PR})
					if err != nil {
						t.Fatal(err)
					}
					subsequent, err := m.Wait(ctx, value.String(next["id"]), 15*time.Second)
					if err != nil || !drift && subsequent["state"] != "succeeded" || drift && subsequent["state"] != "blocked" {
						t.Fatal(drift, err, subsequent)
					}
				}
				control, err := tasks.OpenWorkflow(r.Locations, id, r.Directory)
				if err != nil {
					t.Fatal(err)
				}
				if err := control.PolicyControl(ctx, func(m value.Map) error {
					rows := value.List(value.Obj(m["go_pr_decision_dialogs"])[id])
					if len(rows) != 1 {
						return fmt.Errorf("unexpected clarification count %d", len(rows))
					}
					value.Obj(rows[0])["excerpt"] = "Modified"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if err := r.priorDecisionSources(ctx, Request{ID: tasks.ID()}, value.Map{}); err == nil {
					t.Fatal("damaged answer was accepted")
				}

			}
		})
	}
}
