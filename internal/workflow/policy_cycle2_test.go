package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionPolicyFinalizersStayOutsideOriginalBodySlot(t *testing.T) {
	t.Parallel()
	for _, routed := range []bool{false, true} {
		for _, exact := range []bool{false, true} {
			for _, ambiguous := range []bool{false, true} {
				t.Run(fmt.Sprintf("routed=%v/exact=%v/ambiguous=%v", routed, exact, ambiguous), func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					loc := storage.Locations{Home: t.TempDir()}
					id, dir := tasks.ID(), t.TempDir()
					path := filepath.Join(dir, "sensitive.go")
					if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
						t.Fatal(err)
					}
					p := policyFixture(t, loc, "github.com/o/r", "sensitive.go", ambiguous)
					selector := "0"
					if exact {
						selector = id + "/0"
					}
					p.Bindings[0].Policy.Scope.Tasks = []string{selector}
					w := repairControl(t, loc, id, p)
					request := repairPlan(id, []any{value.Map{"skill": "test:body", "role": "implementation", "required": true}})
					request.Invocation.Options["finalizers"] = []any{value.Map{"skill": "test:finalizer", "role": "completion-reporter", "required": true}}
					request.DecisionPolicies = p
					actualRoot := id
					if routed {
						route := request.Invocation
						request.Invocation = config.Invocation{Skill: "dk-workflows:dk-pr-iter", Options: value.Map{"routes": value.Map{"own_pr": route}}}
						actualRoot += "/own_pr"
					}
					counts := map[string]int{}
					run := func() (Outcome, error) {
						e := &Engine{Config: config.Loader{Locations: loc}, Repository: p.Repository, PolicyDirectory: dir, Lifecycle: w, ExecutionIdentity: "same", Freshness: func(context.Context, Request) (tasks.Capture, error) {
							return tasks.Capture{Fingerprint: "same", Cacheable: true}, nil
						}, Worker: workerFunc(func(ctx context.Context, child Request) (Outcome, error) {
							counts[child.ID]++
							tools, err := ScopedRepositoryTools(dir, true, child)
							if err != nil {
								t.Fatal(err)
							}
							raw, _ := json.Marshal(value.Map{"path": "sensitive.go", "content": "finalized", "expected_sha256": value.Hash([]byte("original"))})
							_, err = validationTool(t, tools, "write_file").Execute(ctx, raw)
							if child.Invocation.Skill == "test:body" {
								if err == nil || !strings.Contains(err.Error(), "binding human gate") {
									t.Fatal("body clarification granted source permission", err)
								}
							} else if err != nil {
								t.Fatal("body slot escaped into nested finalizer write scope", child.ID, child.policyOrigins, err)
							}
							return Outcome{Complete: true}, nil
						})}
						// Exercise nested write policy scopes through an implementation
						// finalizer. Incoming PR review is read-only at every depth.
						e.Handlers = map[string]Handler{"test:finalizer": func(ctx context.Context, parent Request) (Outcome, error) {
							children, err := e.groups(ctx, parent, [][]config.Invocation{{{Skill: "test:final", Role: "implementation", Required: true}}}, []string{"test:finalizer"})
							return aggregate(parent.ID, children), err
						}}
						if routed {
							live := &externalFixture{}
							r := Runtime{Engine: e, Repository: e.Repository, PR: "https://github.com/o/r/pull/1", Directory: dir, API: decisionAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
								if path == "user" {
									return value.Map{"id": 1}, nil
								}
								return live.api(ctx, method, path, body)
							})}
							e.Handlers["dk-workflows:dk-pr-iter"] = r.route
						}
						return e.Execute(ctx, request)
					}
					out, err := run()
					if ambiguous {
						if err == nil || len(counts) != 0 || answerPolicyQuestions(t, w, loc, p.Repository) != 1 {
							t.Fatal("body did not pause before effect", out, err, counts)
						}
						if err = w.Resume(ctx); err != nil {
							t.Fatal(err)
						}
						out, err = run()
					}
					if err != nil || !out.Complete || counts[actualRoot+"/0"] != 1 || counts[actualRoot+"/finalizers/0/0"] != 1 {
						t.Fatal("finalizer inherited body ambiguity", out, err, counts)
					}
					state, _ := policies.Read(ctx, w)
					wantQuestions := 0
					if ambiguous {
						wantQuestions = 1
					}
					if len(state.Questions) != wantQuestions {
						t.Fatal("finalizer opened body clarification", state)
					}
					if content, err := os.ReadFile(path); err != nil || string(content) != "finalized" {
						t.Fatal("unrelated finalizer write not applied", string(content), err)
					}
					if !ambiguous {
						before, _ := storage.Read(filepath.Join(w.Root, "control.json"))
						if err = w.Resume(ctx); err != nil {
							t.Fatal(err)
						}
						if out, err = run(); err != nil || !out.Complete || counts[actualRoot+"/0"] != 1 || counts[actualRoot+"/finalizers/0/0"] != 1 {
							t.Fatal("completed finalizer replayed", out, err, counts)
						}
						after, _ := storage.Read(filepath.Join(w.Root, "control.json"))
						if !value.Equal(before["tasks"], after["tasks"]) {
							t.Fatal("completed task identities/originals/allowances changed")
						}
					}
				})
			}
		}
	}
}

func TestDecisionPolicyPreparedSelectedContextBindsClarification(t *testing.T) {
	t.Parallel()
	for _, changed := range []string{"feedback", "head", "base", "target", "policy", "unselected-feedback", "unselected-policy", "equivalent"} {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			loc := storage.Locations{Home: t.TempDir()}
			id := tasks.ID()
			p := policyFixture(t, loc, "github.com/o/r", "sensitive.go", true)
			p.Bindings[0].Policy.Scope.Paths = nil
			p.Bindings[0].Policy.Scope.Semantic = "security behavior"
			w := repairControl(t, loc, id, p)
			head, base, target, body, fact := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("b", 40), "original feedback", "original named fact"
			reads, calls := 0, 0
			r := Runtime{Directory: t.TempDir(), PR: "https://github.com/o/r/pull/1", Repository: p.Repository, API: decisionAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" && path != "graphql" {
					return nil, fmt.Errorf("unexpected mutation %s %s", method, path)
				}
				switch {
				case path == "repos/o/r/pulls/1":
					pull := handlerPull(head)
					value.Obj(pull["base"])["sha"] = base
					return pull, nil
				case path == "repos/o/r/git/ref/heads/topic":
					return value.Map{"object": value.Map{"sha": head}}, nil
				case path == "repos/o/r/git/ref/heads/main":
					return value.Map{"object": value.Map{"sha": target}}, nil
				case strings.HasPrefix(path, "repos/o/r/issues/1/comments?"):
					reads++
					return []any{value.Map{"id": 1, "body": body}}, nil
				case strings.HasPrefix(path, "repos/o/r/pulls/1/reviews?"), strings.HasPrefix(path, "repos/o/r/pulls/1/comments?"):
					return []any{}, nil
				case path == "graphql":
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": "https://github.com/o/r/pull/1", "headRefOid": head, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false, "endCursor": nil}}}}}}, nil
				}
				return nil, fmt.Errorf("unexpected endpoint %s", path)
			})}
			selected := []string{"head", "base", "target", "feedback", "policy"}
			if changed == "unselected-feedback" {
				selected = []string{"policy"}
			} else if changed == "unselected-policy" {
				selected = []string{"head", "base", "target", "feedback"}
			}
			request := Request{ID: id, Role: "reviewer", Invocation: config.Invocation{Skill: "test:semantic"}, DecisionPolicies: p, Binding: &StageBinding{Inputs: &selected}, Inputs: value.Map{"policy": "original named fact"}}
			var prepared value.Map
			run := func() (Outcome, error) {
				e := Engine{Config: config.Loader{Locations: loc}, Repository: p.Repository, Lifecycle: w, ExecutionIdentity: "same", BeforeLeaf: func(ctx context.Context, child Request) (Request, error) {
					child, err := r.RefreshStageContext(ctx, child)
					if inputSelected(child, "policy") {
						child.Inputs = value.Merge(child.Inputs, value.Map{"policy": fact})
					}
					prepared = child.Inputs
					return child, err
				}, Freshness: func(context.Context, Request) (tasks.Capture, error) {
					return tasks.Capture{Fingerprint: "same", Cacheable: true}, nil
				}, Worker: workerFunc(func(context.Context, Request) (Outcome, error) {
					calls++
					return Outcome{Complete: true}, nil
				})}
				return e.Execute(ctx, request)
			}
			if out, err := run(); err == nil || out.Complete || calls != 0 || prepared == nil {
				t.Fatal("ambiguity did not bind prepared context before native work", out, err, calls, prepared)
			}
			control, _ := storage.Read(filepath.Join(w.Root, "control.json"))
			if len(value.Obj(control["tasks"])) != 0 {
				t.Fatal("clarification reserved an execution allowance", control["tasks"])
			}
			original, _ := policies.Read(ctx, w)
			if len(original.Questions) != 1 || answerPolicyQuestions(t, w, loc, p.Repository) != 1 {
				t.Fatal("preparation created provisional questions", original)
			}
			answered, _ := policies.Read(ctx, w)
			switch changed {
			case "head":
				head = strings.Repeat("c", 40)
			case "base":
				base = strings.Repeat("d", 40)
			case "target":
				target = strings.Repeat("e", 40)
			case "feedback", "unselected-feedback":
				body = "changed feedback"
			case "policy", "unselected-policy":
				fact = "changed named fact"
			}
			if err := w.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			out, err := run()
			state, _ := policies.Read(ctx, w)
			changedSelection := !strings.HasPrefix(changed, "unselected-") && changed != "equivalent"
			if changedSelection {
				if err == nil || out.Complete || calls != 0 || len(state.Questions) != 2 {
					t.Fatal("changed prepared evidence reused stale answer", out, err, calls, state)
				}
				control, _ := storage.Read(filepath.Join(w.Root, "control.json"))
				if len(value.Obj(control["tasks"])) != 0 {
					t.Fatal("changed selected-context question consumed an allowance", control["tasks"])
				}
				if answerPolicyQuestions(t, w, loc, p.Repository) != 1 {
					t.Fatal("missing fresh selected-context clarification")
				}
				if err = w.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				out, err = run()
			} else if len(state.Questions) != 1 {
				t.Fatal("unselected/equivalent evidence churned answer", state)
			}
			if err != nil || !out.Complete || calls != 1 {
				t.Fatal(out, err, calls)
			}
			if changed != "unselected-feedback" && reads < 2 {
				t.Fatal("did not exercise production feedback selection", reads)
			}
			final, _ := policies.Read(ctx, w)
			for qid, q := range answered.Questions {
				if !value.Equal(q, final.Questions[qid]) {
					t.Fatal("new evidence replaced original accepted answer")
				}
			}
		})
	}
}

func TestDecisionPolicyEarlyAdmissionStopsBeforeContextPreparation(t *testing.T) {
	t.Parallel()
	for _, invalid := range []string{"whole-stop", "stale-source", "corrupt-retained-profile"} {
		t.Run(invalid, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			loc := storage.Locations{Home: t.TempDir()}
			id := tasks.ID()
			p := policyFixture(t, loc, "remote:github.com/o/r", "sensitive.go", true)
			p.Bindings[0].Policy.Scope.Paths = nil
			if invalid == "whole-stop" {
				p.Bindings[0].Policy.StopWorkflow = true
				p.Bindings[0].Policy.Ambiguity = ""
			}
			if invalid == "stale-source" {
				store, err := preferences.New(loc, "", "remote:github.com/o/r")
				if err != nil {
					t.Fatal(err)
				}
				record := value.Map{"id": "gate", "owner": value.Map{"type": "user"}, "prompt": "Ask before semantic work", "scope": value.Map{"include": []any{value.Map{"type": "glob", "path": "**"}}}}
				save := func() {
					t.Helper()
					proposal, err := store.Prepare(value.Map{"upsert": []any{record}})
					if err != nil {
						t.Fatal(err)
					}
					if _, err = store.Commit(ctx, proposal); err != nil {
						t.Fatal(err)
					}
				}
				save()
				policy := policies.Policy{ID: "gate", Source: policies.Source{Kind: "preference", ID: "gate", Quote: "Ask before semantic work"}, Instruction: "Ask before semantic work", Interpretation: "semantic", Evidence: "User preference requires a gate", Ambiguity: "Does semantic work include this task?"}
				p, err = (policies.Resolver{Locations: loc, Repository: "remote:github.com/o/r"}).Admit("original", policies.Admission{Policies: []policies.Policy{policy}})
				if err != nil {
					t.Fatal(err)
				}
				record["prompt"] = "Ask before semantic work; a new governing source"
				save()
			}
			w := repairControl(t, loc, id, p)
			if invalid == "corrupt-retained-profile" {
				control, _ := storage.Read(filepath.Join(w.Root, "control.json"))
				delete(control, "go_decision_policies")
				if err := storage.Write(filepath.Join(w.Root, "control.json"), control); err != nil {
					t.Fatal(err)
				}
			}
			prepared, calls := 0, 0
			e := Engine{Config: config.Loader{Locations: loc}, Repository: "remote:github.com/o/r", Lifecycle: w, ExecutionIdentity: "same", BeforeLeaf: func(_ context.Context, r Request) (Request, error) { prepared++; return r, nil }, Worker: workerFunc(func(context.Context, Request) (Outcome, error) { calls++; return Outcome{Complete: true}, nil })}
			out, err := e.Execute(ctx, Request{ID: id, Role: "reviewer", Invocation: config.Invocation{Skill: "test:semantic"}, DecisionPolicies: p})
			if err == nil || out.Complete || prepared != 0 || calls != 0 {
				t.Fatal("governing admission deferred until preparation/native work", invalid, out, err, prepared, calls)
			}
			if invalid != "corrupt-retained-profile" {
				state, err := policies.Read(ctx, w)
				if err != nil || len(state.Questions) != 0 {
					t.Fatal("early authority failure created an ambiguity question", state, err)
				}
			}
		})
	}
}
