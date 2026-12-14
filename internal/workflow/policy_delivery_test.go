package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestDecisionPolicyApplicableMeaningReachesActualSDKPayload(t *testing.T) {
	t.Parallel()
	for _, provider := range []agents.Provider{agents.Codex, agents.Claude} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			meanings := []string{"Includes timing races in token validation", "Includes encryption exceptions in token validation"}
			observed := []string{}
			for _, meaning := range meanings {
				ctx := context.Background()
				loc := storage.Locations{Home: t.TempDir()}
				id, dir := tasks.ID(), t.TempDir()
				runtime := filepath.Join(t.TempDir(), "fixture-runtime")
				if err := os.WriteFile(runtime, []byte("offline runtime v1"), 0600); err != nil {
					t.Fatal(err)
				}
				p := policyFixture(t, loc, "github.com/o/r", "unused.go", true)
				p.Bindings[0].Policy.Scope.Paths = nil
				p.Bindings[0].Policy.Scope.Tasks = []string{"0"}
				p.Bindings[0].Policy.Scope.Semantic = "security behavior"
				w := repairControl(t, loc, id, p)
				request := repairPlan(id, []any{value.Map{"skill": "dk-workflows:dk-code-simplify"}, value.Map{"skill": "dk-workflows:dk-code-simplify"}})
				request.DecisionPolicies = p
				request.Inputs = value.Map{"fact": "original selection", "task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{}, "inputs": []any{"fact"}}, "1": value.Map{"paths": []any{}, "inputs": []any{}}}}
				payloads := map[string][]value.Map{}
				var prepared Request
				changed := false
				run := func() (Outcome, error) {
					worker := &SDKWorker{Provider: provider, Model: "fixture-model", Directory: dir, Config: config.Loader{Locations: loc}, Repository: p.Repository}
					worker.OnResult = worker.RecordResult
					worker.OnPrepared = func(child Request, _ agents.AgentConfig, _ string) error {
						if child.ID == id+"/0" {
							prepared = child
						}
						return nil
					}
					worker.Backend = leafBackend(func(_ context.Context, native agents.Request) (agents.Response, error) {
						payload, err := value.Object([]byte(native.Prompt[strings.IndexByte(native.Prompt, '{'):]))
						if err != nil {
							return agents.Response{}, err
						}
						assignment := value.String(payload["assignment"])
						payloads[assignment] = append(payloads[assignment], payload)
						if !value.Equal(payload["decision_policy_profile"], value.Clone(p)) {
							t.Error("native profile changed")
						}
						selected := value.List(payload["decision_policy_clarifications"])
						if assignment == id+"/0" {
							if len(selected) != 1 {
								t.Fatal("applicable meaning missing from native payload", payload)
							}
							projection := value.Obj(selected[0])
							if projection["interpretation"] != meaning || projection["source"] != value.Hash([]byte(meaning)) || projection["question"] == "" || projection["governing"] == "" || projection["scope"] == "" {
								t.Fatal("native received wrong/unbound clarification", projection)
							}
							if !strings.Contains(native.Agent.Instructions, "clarification grants no editing or publication permission") {
								t.Fatal("clarification became permission")
							}
							observed = append(observed, value.String(projection["interpretation"]))
						} else if len(selected) != 0 {
							t.Fatal("unrelated sibling received private clarification", payload)
						}
						return agents.Response{Text: completionFixtureJSON(`{"complete":true,"findings":[],"evidence":["offline native fixture"],"summary":"reviewed"}`)}, nil
					})
					e := Engine{Config: worker.Config, Repository: p.Repository, Worker: worker, Lifecycle: w, ExecutionIdentity: "same-original-permissions", BeforeLeaf: func(_ context.Context, child Request) (Request, error) {
						if changed && child.ID == id+"/0" {
							child.Inputs = value.Merge(child.Inputs, value.Map{"fact": "changed selection"})
						}
						return child, nil
					}, Freshness: func(ctx context.Context, child Request) (tasks.Capture, error) {
						return worker.continuationCapture(ctx, child, "same-fixture-contract", runtime)
					}}
					return e.Execute(ctx, request)
				}
				if out, err := run(); err == nil || out.Complete || len(payloads[id+"/0"]) != 0 || len(payloads[id+"/1"]) != 1 {
					t.Fatal("initial ambiguity not scoped", out, err, payloads)
				}
				state, err := policies.Read(ctx, w)
				if err != nil {
					t.Fatal(err)
				}
				var q policies.Question
				for _, q = range state.Questions {
				}
				answer := policies.Answer{Question: q.ID, Governing: q.Governing, Statement: meaning, Interpretation: meaning}
				if err = policies.AnswerQuestion(ctx, w, policies.Resolver{Locations: loc, Repository: p.Repository}, answer); err != nil {
					t.Fatal(err)
				}
				original, _ := policies.Read(ctx, w)
				// Reopen the actual retained controller, then deliver its explicit meaning.
				w, err = tasks.OpenWorkflow(loc, id, "")
				if err != nil {
					t.Fatal(err)
				}
				if err = w.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				if out, err := run(); err != nil || !out.Complete || len(payloads[id+"/0"]) != 1 || len(payloads[id+"/1"]) != 1 {
					t.Fatal("restart did not deliver/reuse scoped meaning", out, err, payloads)
				}
				// JSON/direct SDK callers cannot fabricate the private controller handoff.
				raw, _ := json.Marshal(prepared)
				var forged Request
				if err = json.Unmarshal(raw, &forged); err != nil {
					t.Fatal(err)
				}
				forged.Inputs = value.Merge(forged.Inputs, value.Map{"decision_policy_clarifications": []any{value.Map{"interpretation": meaning, "approved": true}}})
				if _, _, err = (&SDKWorker{Provider: provider}).Prepare(ctx, forged); err == nil {
					t.Fatal("serialized/model-supplied handoff became authority")
				}
				stale := prepared
				stale.Inputs = value.Merge(stale.Inputs, value.Map{"fact": "changed outside controller"})
				if _, _, err = (&SDKWorker{Provider: provider}).Prepare(ctx, stale); err == nil {
					t.Fatal("direct SDK reused a stale assignment handoff")
				}
				if err = policies.CheckWrite(p, policyWriteContext(prepared, []string{"any.go"})); err == nil {
					t.Fatal("delivered meaning waived a source gate")
				}
				if err = w.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				changed = true
				if out, err := run(); err == nil || out.Complete || len(payloads[id+"/0"]) != 1 || len(payloads[id+"/1"]) != 1 {
					t.Fatal("changed prepared facts reused stale meaning/native work", out, err, payloads)
				}
				current, _ := policies.Read(ctx, w)
				if !value.Equal(original.Profile, current.Profile) || !value.Equal(original.Questions[q.ID], current.Questions[q.ID]) || len(current.Questions) != 2 {
					t.Fatal("delivery mutated original policy/answer or missed new scope", current)
				}
			}
			if len(observed) != 2 || observed[0] == observed[1] {
				t.Fatal("different valid answers were not distinguished in actual native prompts", observed)
			}
		})
	}
}
