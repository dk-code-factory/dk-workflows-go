package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func repairPlan(id string, children []any) Request {
	return Request{ID: id, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-fix", Options: value.Map{"tasks": children, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}}, Inputs: value.Map{}}
}
func repairControl(t *testing.T, loc storage.Locations, id string, p *policies.Profile) *tasks.Workflow {
	t.Helper()
	w, err := tasks.CreateWorkflow(context.Background(), loc, id, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = policies.Bind(context.Background(), w, p); err != nil {
		t.Fatal(err)
	}
	return w
}
func answerPolicyQuestions(t *testing.T, w *tasks.Workflow, loc storage.Locations, repository string) int {
	t.Helper()
	state, err := policies.Read(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, q := range state.Questions {
		if q.Answer != nil {
			continue
		}
		if err = policies.AnswerQuestion(context.Background(), w, policies.Resolver{Locations: loc, Repository: repository}, policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Yes, this concern applies to this semantic assignment", Interpretation: "this concern applies to this semantic assignment"}); err != nil {
			t.Fatal(err)
		}
		n++
	}
	return n
}
func TestDecisionPolicyDirectSlotDoesNotSelectUnrelatedNestedSlot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	p := policyFixture(t, loc, "repo", "sensitive.go", true)
	p.Bindings[0].Policy.Scope.Tasks = []string{"0"}
	w := repairControl(t, loc, id, p)
	leaf := value.Map{"skill": "test:leaf", "role": "reviewer"}
	nested := config.Invocation{Skill: "dk-workflows:dk-pr-reviewers-run", Required: true, Options: value.Map{"reviewers": []any{leaf}}}
	request := repairPlan(id, []any{value.Clone(nested), value.Clone(nested)})
	request.DecisionPolicies = p
	var mu sync.Mutex
	counts := map[string]int{}
	e := Engine{Config: config.Loader{Locations: loc}, Repository: "repo", Lifecycle: w, ExecutionIdentity: "same", Dependencies: func(Request, []Outcome) ([]Outcome, error) { return nil, nil }, Freshness: func(context.Context, Request) (tasks.Capture, error) {
		return tasks.Capture{Fingerprint: "same", Cacheable: true}, nil
	}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		mu.Lock()
		counts[r.ID]++
		mu.Unlock()
		return Outcome{Complete: true}, nil
	})}
	out, err := e.Execute(ctx, request)
	if err == nil || out.Complete || counts[id+"/0/0"] != 0 || counts[id+"/1/0"] != 1 {
		t.Fatal("direct slot leaked into unrelated nested subtree", out, err, counts)
	}
	state, _ := policies.Read(ctx, w)
	if len(state.Questions) != 1 {
		t.Fatal("unrelated nested task asked another question", state)
	}
}
func TestDecisionPolicyHoistedReviewersRetainEveryOriginalStage(t *testing.T) {
	t.Parallel()
	for _, schedule := range []string{"start", "both"} {
		for _, shared := range []bool{false, true} {
			t.Run(schedule+"/shared="+fmt.Sprint(shared), func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				loc := storage.Locations{Home: t.TempDir()}
				id := tasks.ID()
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "sensitive.go"), []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
				reviewer := value.Map{"skill": "test:shared", "schedule": schedule}
				stage := value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{reviewer}}}
				second := value.Clone(stage).(value.Map)
				if shared {
					value.Obj(second["options"])["reviewers"] = []any{reviewer, value.Map{"skill": "test:cycle"}}
				}
				request := repairPlan(id, []any{value.Map{"skill": "test:body", "role": "reviewer"}, stage, second})
				p := policyFixture(t, loc, "repo", "sensitive.go", true)
				p.Bindings[0].Policy.Scope.Tasks = []string{id + "/2"}
				request.DecisionPolicies = p
				w := repairControl(t, loc, id, p)
				counts := map[string]int{}
				var mu sync.Mutex
				run := func() (Outcome, error) {
					e := Engine{Config: config.Loader{Locations: loc}, Repository: "repo", PolicyDirectory: dir, Lifecycle: w, ExecutionIdentity: "same", Freshness: func(context.Context, Request) (tasks.Capture, error) {
						return tasks.Capture{Fingerprint: "same", Cacheable: true}, nil
					}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
						mu.Lock()
						counts[r.ID]++
						mu.Unlock()
						if r.Invocation.Skill == "test:shared" {
							if err := policies.CheckWrite(p, policyWriteContext(r, []string{"sensitive.go"})); err == nil {
								t.Error("scheduled task origin lost at write boundary")
							}
						}
						return Outcome{Complete: true, Report: value.Map{"findings": []any{}}}, nil
					})}
					return e.Execute(ctx, request)
				}
				out, err := run()
				if err == nil || out.Complete || len(counts) != 0 {
					t.Fatal("original-stage gate was lost at hoisting/shared-reviewer dedup", out, err, counts)
				}
				state, _ := policies.Read(ctx, w)
				if len(state.Questions) != 1 {
					t.Fatal(state)
				}
				// Complete only newly applicable clarifications. Finished phases keep their
				// original task IDs/results and never rerun across these continuations.
				for round := 0; round < 5 && !out.Complete; round++ {
					if answerPolicyQuestions(t, w, loc, "repo") == 0 {
						t.Fatal("blocked without a scoped question", out, err)
					}
					if err = w.Resume(ctx); err != nil {
						t.Fatal(err)
					}
					out, err = run()
				}
				if err != nil || !out.Complete {
					t.Fatal(out, err, counts)
				}
				expectedStart := id + "/reviewer-stages/0/start/0"
				if counts[expectedStart] != 1 {
					t.Fatal("changed/repeated existing scheduled identity", counts)
				}
				if schedule == "both" && counts[id+"/reviewer-stages/0/end/0"] != 1 {
					t.Fatal("both phase lost existing identity or allowance", counts)
				}
				for task, n := range counts {
					if n != 1 {
						t.Fatal("completed semantic task replayed", task, n)
					}
				}
			})
		}
	}
}
func TestDecisionPolicyClarificationRequiresEquivalentSemanticAssignments(t *testing.T) {
	t.Parallel()
	for _, difference := range []string{"equivalent", "instructions", "options"} {
		t.Run(difference, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			loc := storage.Locations{Home: t.TempDir()}
			id := tasks.ID()
			p := policyFixture(t, loc, "repo", "same.go", true)
			w := repairControl(t, loc, id, p)
			first := value.Map{"skill": "test:semantic", "role": "reviewer", "instructions": "Assess compatibility of token parsing", "options": value.Map{"purpose": "compatibility"}}
			second := value.Clone(first).(value.Map)
			if difference == "instructions" {
				second["instructions"] = "Assess security of token parsing"
			}
			if difference == "options" {
				second["options"] = value.Map{"purpose": "security"}
			}
			request := repairPlan(id, []any{first, second})
			request.DecisionPolicies = p
			calls := map[string]int{}
			run := func() (Outcome, error) {
				e := Engine{Config: config.Loader{Locations: loc}, Repository: "repo", Lifecycle: w, ExecutionIdentity: "same", Freshness: func(context.Context, Request) (tasks.Capture, error) {
					return tasks.Capture{Fingerprint: "same", Cacheable: true}, nil
				}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
					calls[r.ID]++
					return Outcome{Complete: true}, nil
				})}
				return e.Execute(ctx, request)
			}
			if _, err := run(); err == nil {
				t.Fatal("ambiguous initial assignment admitted")
			}
			if answerPolicyQuestions(t, w, loc, "repo") != 1 {
				t.Fatal("missing initial question")
			}
			if err := w.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			out, err := run()
			if difference == "equivalent" {
				if err != nil || !out.Complete || calls[id+"/1"] != 1 {
					t.Fatal("equivalent sibling failed answer reuse", out, err, calls)
				}
			} else {
				if err == nil || out.Complete || calls[id+"/1"] != 0 {
					t.Fatal("non-equivalent assignment reused answer", out, err, calls)
				}
				state, _ := policies.Read(ctx, w)
				if len(state.Questions) != 2 {
					t.Fatal("semantic evidence not scoped", state)
				}
			}
		})
	}
}
func TestDecisionPolicyStandaloneKnownRolePrecedesAdmissionWithoutIdentityChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	p := policyFixture(t, loc, "repo", "same.go", true)
	p.Bindings[0].Policy.Scope.Modes = []string{"implementation"}
	w := repairControl(t, loc, id, p)
	request := Request{ID: id, Invocation: config.Invocation{Skill: "dk-workflows:dk-code-simplify"}, Inputs: value.Map{}, DecisionPolicies: p}
	configured, err := (config.Loader{Locations: loc}).Configured(request.Invocation, "repo", "")
	if err != nil {
		t.Fatal(err)
	}
	originalIdentityRequest := request
	originalIdentityRequest.Invocation = configured
	calls := 0
	e := Engine{Config: config.Loader{Locations: loc}, Repository: "repo", Lifecycle: w, ExecutionIdentity: "same", Freshness: func(context.Context, Request) (tasks.Capture, error) {
		return tasks.Capture{Fingerprint: "same", Cacheable: true}, nil
	}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		calls++
		if r.Role != "reviewer" {
			t.Error("known role lost", r.Role)
		}
		return Outcome{Complete: true}, nil
	})}
	if out, err := e.Execute(ctx, request); err != nil || !out.Complete || calls != 1 {
		t.Fatal("implementation-only rule paused known standalone reviewer", out, err, calls)
	}
	control, _ := storage.Read(filepath.Join(w.Root, "control.json"))
	row := value.Obj(value.Obj(control["tasks"])[id])
	want := value.MustDigest(value.Map{"request": stageIdentity(originalIdentityRequest), "execution": "same"})
	if row["identity"] != want {
		t.Fatal("role inference changed retained admission identity", row["identity"], want)
	}
	state, _ := policies.Read(ctx, w)
	if len(state.Questions) != 0 {
		t.Fatal("unrelated mode asked a question")
	}
	// Explicit purpose overrides remain binding; unknown purpose stays fail-closed.
	for _, role := range []string{"implementation", ""} {
		other := request
		other.ID = "standalone"
		other.Role = role
		e.Lifecycle = nil
		if role == "" {
			other.Invocation.Skill = "test:unknown"
		}
		if _, err := e.Execute(ctx, other); err == nil {
			t.Fatal("explicit/unknown role gate bypassed", role)
		}
	}
	if calls != 1 {
		t.Fatal("native work began before role/policy admission")
	}
}

func TestDecisionPolicyCompletedReuseRechecksGoverningSourceAtAcceptance(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"preparation", "capture", "acceptance-capture"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			loc := storage.Locations{Home: t.TempDir()}
			repository := "remote:github.com/o/r"
			id := tasks.ID()
			store, err := preferences.New(loc, "", repository)
			if err != nil {
				t.Fatal(err)
			}
			record := value.Map{"id": "gate", "owner": value.Map{"type": "user"}, "prompt": "Ask before changing sensitive code", "scope": value.Map{"include": []any{value.Map{"type": "file", "path": "sensitive.go"}}}}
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
			policy := policies.Policy{ID: "gate", Source: policies.Source{Kind: "preference", ID: "gate", Quote: "Ask before changing sensitive code"}, Instruction: "Ask before changing sensitive code", Interpretation: "structured"}
			p, err := (policies.Resolver{Locations: loc, Repository: repository}).Admit("original", policies.Admission{Policies: []policies.Policy{policy}})
			if err != nil {
				t.Fatal(err)
			}
			w := repairControl(t, loc, id, p)
			request := repairPlan(id, []any{value.Map{"skill": "test:read", "role": "reviewer"}, value.Map{"skill": "test:dependent", "role": "reviewer"}, value.Map{"skill": "test:independent", "role": "reviewer"}})
			request.DecisionPolicies = p
			request.Inputs = value.Map{"task_bindings": value.Map{"0": value.Map{"paths": []any{"sensitive.go"}}, "1": value.Map{"paths": []any{"dependent.go"}}, "2": value.Map{"paths": []any{"independent.go"}}}, "task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}}
			counts := map[string]int{}
			reusing := false
			captures := 0
			changed := false
			mutate := func() {
				if changed {
					return
				}
				record["prompt"] = "Ask before changing sensitive code; the source changed"
				save()
				changed = true
			}
			run := func() (Outcome, error) {
				e := Engine{Config: config.Loader{Locations: loc}, Repository: repository, Lifecycle: w, ExecutionIdentity: "same", BeforeLeaf: func(_ context.Context, r Request) (Request, error) {
					if reusing && r.ID == id+"/0" && when == "preparation" {
						mutate()
					}
					return r, nil
				}, Freshness: func(_ context.Context, r Request) (tasks.Capture, error) {
					if reusing && r.ID == id+"/0" {
						captures++
						if when == "capture" && captures == 1 || when == "acceptance-capture" && captures == 2 {
							mutate()
						}
					}
					return tasks.Capture{Fingerprint: "same-source-only-capture", Cacheable: true}, nil
				}, Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
					counts[r.ID]++
					return Outcome{Complete: true, Report: value.Map{"original": r.ID}}, nil
				})}
				return e.Execute(ctx, request)
			}
			if out, err := run(); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			before, _ := storage.Read(filepath.Join(w.Root, "control.json"))
			originalRow := value.Clone(value.Obj(before["tasks"])[id+"/0"])
			original, err := w.Outcome(value.Obj(originalRow))
			if err != nil {
				t.Fatal(err)
			}
			if err = w.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			reusing = true
			out, err := run()
			if !changed || err == nil || out.Complete || !strings.Contains(err.Error(), "needs-refresh") {
				t.Fatal("reuse accepted changed governing source", out, err, changed)
			}
			after, _ := storage.Read(filepath.Join(w.Root, "control.json"))
			if !value.Equal(originalRow, value.Obj(after["tasks"])[id+"/0"]) {
				t.Fatal("rejected reuse replaced success/allowances")
			}
			retained, err := w.Outcome(value.Obj(originalRow))
			if err != nil || string(retained) != string(original) {
				t.Fatal("rejected reuse changed immutable original", err)
			}
			for task, count := range counts {
				if count != 1 {
					t.Fatal("native original replayed", task, count)
				}
			}
			outcomes, ok := out.Report["tasks"].([]Outcome)
			if !ok || len(outcomes) != 3 {
				t.Fatal(out)
			}
			dependent := outcomes[1]
			if dependent.Complete || !strings.Contains(dependent.Error, "blocked by dependency") {
				t.Fatal("stale reused result released dependent", dependent)
			}
		})
	}
}

func TestDecisionPolicyRelativeSlotSurvivesActualOwnershipRouting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	p := policyFixture(t, loc, "github.com/o/r", "same.go", true)
	p.Bindings[0].Policy.Scope.Tasks = []string{"0"}
	w := repairControl(t, loc, id, p)
	calls := 0
	e := Engine{Config: config.Loader{Locations: loc}, Repository: p.Repository, Lifecycle: w, ExecutionIdentity: "same", Worker: workerFunc(func(context.Context, Request) (Outcome, error) { calls++; return Outcome{Complete: true}, nil })}
	runtime := Runtime{Engine: &e, Repository: p.Repository, Locations: loc, Directory: t.TempDir(), PR: "https://github.com/o/r/pull/1", API: decisionAPI(func(_ context.Context, _, path string, _ value.Map) (any, error) {
		switch path {
		case "repos/o/r/pulls/1":
			return handlerPull(strings.Repeat("a", 40)), nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": strings.Repeat("a", 40)}}, nil
		case "user":
			return value.Map{"id": 1}, nil
		default:
			return nil, fmt.Errorf("unexpected fixture path %s", path)
		}
	})}
	// This fixture owns routing only; repository-decision preparation has its own
	// controller fixtures. Policy clarification now follows prepared inputs.
	e.Handlers = map[string]Handler{"dk-workflows:dk-pr-iter": runtime.route}
	route := repairPlan("", []any{value.Map{"skill": "test:semantic", "role": "reviewer"}}).Invocation
	request := Request{ID: id, DecisionPolicies: p, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-iter", Options: value.Map{"routes": value.Map{"own_pr": route}}}}
	if out, err := e.Execute(ctx, request); err == nil || out.Complete || !strings.Contains(err.Error(), "scoped policy clarification") || calls != 0 {
		t.Fatal("routing lost logical direct-slot gate", out, err, calls)
	}
	state, _ := policies.Read(ctx, w)
	if len(state.Questions) != 1 {
		t.Fatal("routing manufactured or omitted scoped questions", state)
	}
}
func TestDecisionPolicyCompletedReuseRechecksDecisionProofAfterCapture(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	repository := "github.com/o/r"
	store, err := decisions.New(loc, repository, "")
	if err != nil {
		t.Fatal(err)
	}
	src, err := store.Capture(ctx, decisions.Source{ID: "proof", Kind: "user", Author: "user:42", CheckedAt: "2026-12-14T12:00:00Z"}, []byte("Preserve security context"))
	if err != nil {
		t.Fatal(err)
	}
	d := decisions.Decision{ID: "security", Revision: 1, Constraint: "Preserve security context", Rationale: "Context isolates requests", UnsafeSimplification: "Reuse one context", Consequence: "Requests leak context", Scope: decisions.Scope{Statement: "Security context", Clauses: []decisions.Clause{{RepositoryWide: true}}}, Status: "confirmed", Sources: []string{src.ID}, DiscoveredAt: src.CheckedAt, VerifiedAt: src.CheckedAt, Verification: "assessment"}
	if _, err = store.Update(ctx, "", func(c *decisions.Catalog) error {
		c.Assessments[d.Verification] = decisions.Assessment{Decision: d.ID, Supported: true, Explanation: "offline independent evidence", Execution: "fixture-native", At: d.VerifiedAt, AuthoritySource: src.ID, AuthorityQuote: d.Constraint, Subject: decisions.AssessmentSubject(d)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = store.PutDecision(ctx, "", d); err != nil {
		t.Fatal(err)
	}
	policy := policies.Policy{ID: "decision", Source: policies.Source{Kind: "decision", ID: d.ID, Quote: d.Constraint}, Instruction: "Ask before exceptions", Interpretation: "structured", Scope: policies.Scope{Tasks: []string{"0"}, DecisionExceptions: []string{d.ID}}}
	p, err := (policies.Resolver{Locations: loc, Repository: repository}).Admit("original", policies.Admission{Policies: []policies.Policy{policy}})
	if err != nil {
		t.Fatal(err)
	}
	w := repairControl(t, loc, id, p)
	request := repairPlan(id, []any{value.Map{"skill": "test:read", "role": "reviewer"}, value.Map{"skill": "test:dependent", "role": "reviewer"}})
	request.DecisionPolicies = p
	reusing := false
	captures := 0
	calls := 0
	run := func() (Outcome, error) {
		e := Engine{Config: config.Loader{Locations: loc}, Repository: repository, Lifecycle: w, ExecutionIdentity: "same", Freshness: func(_ context.Context, r Request) (tasks.Capture, error) {
			if reusing && r.ID == id+"/0" {
				captures++
				if captures == 2 {
					if _, err := store.Update(ctx, "", func(c *decisions.Catalog) error {
						source := c.Sources[src.ID]
						source.Stale = true
						c.Sources[src.ID] = source
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
			}
			return tasks.Capture{Fingerprint: "same-source", Cacheable: true}, nil
		}, Worker: workerFunc(func(context.Context, Request) (Outcome, error) { calls++; return Outcome{Complete: true}, nil })}
		return e.Execute(ctx, request)
	}
	if out, err := run(); err != nil || !out.Complete || calls != 2 {
		t.Fatal(out, err, calls)
	}
	before, _ := storage.Read(filepath.Join(w.Root, "control.json"))
	original := value.Clone(value.Obj(before["tasks"])[id+"/0"])
	if err = w.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	reusing = true
	if out, err := run(); err == nil || out.Complete || !strings.Contains(err.Error(), "needs-refresh") || calls != 2 {
		t.Fatal("stale decision proof accepted/replayed semantic work", out, err, calls)
	}
	after, _ := storage.Read(filepath.Join(w.Root, "control.json"))
	if !value.Equal(original, value.Obj(after["tasks"])[id+"/0"]) {
		t.Fatal("decision source rejection rewrote original/allowances")
	}
}
