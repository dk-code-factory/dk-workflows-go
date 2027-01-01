package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestDevelopmentOriginalAuthorityThroughActualPRRoutingAndSDK(t *testing.T) {
	t.Parallel()
	for _, originless := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent-later-profile", true: "path-origin-and-independent-later-profile"}[originless], func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newIssueAlternativeFixture(t)
			f.originless = originless
			if originless {
				if _, err := tasks.Git(ctx, f.dir, "remote", "remove", "origin"); err != nil {
					t.Fatal(err)
				}
			}
			f.policy = &policies.Policy{ID: "original-sensitive", Source: policies.Source{Kind: "request", Quote: "Ask before implementation changes."}, Instruction: "Ask before implementation changes.", Scope: policies.Scope{Modes: []string{"implementation"}, Tasks: []string{"0"}, Paths: []decisions.Selector{{Kind: "file", Path: "sensitive.go"}}, Semantic: "Sensitive parser behavior"}, Interpretation: "semantic", Evidence: "Original request includes sensitive parser behavior", Ambiguity: "Does sensitive parser behavior include this source?"}
			for _, name := range []string{"sensitive.go", "independent.go", "later.go"} {
				if err := os.WriteFile(filepath.Join(f.dir, name), []byte("original "+name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			status, err := f.run(nil)
			if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
				t.Fatal(status, err)
			}
			original := mustRetainedDevelopment(t, f)
			before, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
			m := f.manager()
			if originless {
				_, err = m.LinkDevelopmentPRToRepository(ctx, f.id, "https://github.com/o/r/pull/9", "github.com/o/r")
			} else {
				_, err = m.LinkDevelopmentPR(ctx, f.id, "https://github.com/o/r/pull/9")
			}
			if err != nil {
				t.Fatal(err)
			}
			f.bound = true
			loader := config.Loader{Locations: f.loc}
			laterValidation := &config.ValidationOptions{BroadLocation: "local"}
			selected, err := loader.Validation("github.com/o/r", "", laterValidation)
			if err != nil {
				t.Fatal(err)
			}
			var laterPolicy *policies.Profile
			if originless {
				laterPolicy = policyFixture(t, f.loc, "github.com/o/r", "later.go", false)
			}
			root := tasks.ID()
			leaf := root + "/own_pr/0"
			nativeCalls, writeAttempts := 0, 0
			var delivered value.Map
			var prepared Request
			runtime := &Runtime{Locations: f.loc, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: f.dir, API: f.api()}
			worker := &SDKWorker{Provider: agents.Codex, Model: "gpt-offline-fixture", Directory: f.dir, Config: loader, Repository: runtime.Repository}
			worker.OnResult = worker.RecordResult
			worker.AssignmentSetup = func(ctx context.Context, p agents.Provider, r Request) (map[string]any, string, error) {
				return InstallAssignment(ctx, f.runtime, p, r, loader, runtime.Repository, "")
			}
			worker.AssignmentReader = func(name string) (agents.Tool, error) { return AssignmentReader(f.runtime, name) }
			worker.ToolsContext = func(ctx context.Context, r Request) ([]agents.Tool, error) {
				return runtime.RepositoryToolsContext(ctx, r.Role == "implementation", r)
			}
			worker.OnPrepared = func(r Request, _ agents.AgentConfig, _ string) error {
				if r.ID == leaf {
					prepared = r
				}
				return nil
			}
			worker.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
				payload, e := value.Object([]byte(native.Prompt[strings.IndexByte(native.Prompt, '{'):]))
				if e != nil {
					return agents.Response{}, e
				}
				report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{"offline-source"}, "summary": "bounded semantic result"}
				if strings.HasSuffix(value.String(payload["assignment"]), "/decisions-requirements/reconcile") {
					report["decisions"], report["open_questions"] = []any{}, []any{}
				}
				switch payload["role"] {
				case "repository-decision-plan-areas":
					report["areas"] = []any{}
				case "repository-decision-discover", "repository-decision-maintenance":
					report["candidates"] = []any{}
					report["boundaries"], report["questions"] = []any{}, []any{}
				case "repository-decision-semantic-search":
					report["matched_ids"] = []any{}
				}
				if payload["assignment"] == leaf {
					nativeCalls++
					delivered = payload
					if value.String(value.Obj(payload["inputs"])["probe"]) == "protected-write" {
						for _, tool := range native.Agent.Tools {
							if tool.Name == "write_file" {
								writeAttempts++
								_, e = tool.Execute(ctx, json.RawMessage(`{"path":"sensitive.go","content":"forbidden"}`))
								if e == nil || !strings.Contains(e.Error(), "binding human gate original-sensitive") {
									t.Errorf("original gate did not withhold affected write: %v", e)
								}
							}
						}
					}
				}
				raw, _ := value.Canonical(completionFixtureReport(report))
				return agents.Response{Text: string(raw)}, nil
			})
			runtime.Engine = &Engine{Config: loader, Repository: runtime.Repository, Worker: worker}
			runtime.DecisionWorker = &DecisionInvestigator{Base: worker, Locations: f.loc, Directory: f.dir, API: f.api(), Start: tasks.StartOptions{Run: root, Cycle: root}}
			baseAPI := runtime.API
			runtime.API = issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
				switch {
				case strings.Contains(path, "/comments?") || strings.Contains(path, "/reviews?"):
					return []any{}, nil
				case path == "graphql" && strings.Contains(value.String(body["query"]), "reviewThreads"):
					return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": runtime.PR, "headRefOid": f.tip, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
				}
				return baseAPI.Call(ctx, method, path, body)
			})
			runtime.Bind()
			run := func(path, probe string) (Outcome, error) {
				fix := repairPlan(root, []any{value.Map{"instructions": "Perform bounded parser implementation analysis", "role": "implementation", "required": true}}).Invocation
				return runtime.Engine.Execute(ctx, Request{ID: root, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-iter", Options: value.Map{"routes": value.Map{"own_pr": fix}}}, Inputs: value.Map{"probe": probe}, Binding: &StageBinding{Paths: &[]string{path}}, DecisionPolicies: laterPolicy, Validation: laterValidation, ValidationProfile: &selected})
			}
			out, err := run("sensitive.go", "protected-write")
			if err == nil || !strings.Contains(err.Error(), "scoped policy clarification required") || out.Complete || nativeCalls != 0 || writeAttempts != 0 {
				t.Fatal("original scoped gate disappeared on linked PR leaf", out, err, nativeCalls, writeAttempts)
			}
			state, err := policies.Read(ctx, f.last.Engine.Lifecycle)
			if err != nil || len(state.Questions) != 1 {
				t.Fatal(state, err)
			}
			var q policies.Question
			for _, q = range state.Questions {
			}
			out, err = run("independent.go", "read-only")
			if err != nil || !out.Complete || nativeCalls != 1 {
				t.Fatal("original scoped gate blocked unrelated work", out, err, nativeCalls)
			}
			if !value.Equal(delivered["decision_policy_profile"], value.Clone(laterPolicy)) || !value.Equal(value.Obj(delivered["development_authority"])["decision_policy_profile"], value.Clone(original.SelectedPolicies)) || !value.Equal(value.Obj(delivered["development_authority"])["validation_profile"], value.Clone(original.SelectedValidation)) || !value.Equal(delivered["validation_profile"], value.Clone(selected)) {
				t.Fatal("SDK replaced original or later authority", delivered)
			}
			// The answer is written through the original manager/control, preserving its
			// sourced question and path repository identity rather than re-admitting it.
			if _, err = m.Answer(ctx, f.id, policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "This gate includes this parser source", Interpretation: "includes this parser source"}); err != nil {
				t.Fatal(err)
			}
			out, err = run("sensitive.go", "protected-write")
			if err != nil || !out.Complete || nativeCalls != 2 || writeAttempts != 1 {
				t.Fatal("applicable original meaning did not reach bounded native assignment", out, err, nativeCalls, writeAttempts)
			}
			clarifications := value.List(delivered["development_policy_clarifications"])
			if len(clarifications) != 1 || value.Obj(clarifications[0])["question"] != q.ID || value.Obj(clarifications[0])["source"] != value.Hash([]byte("This gate includes this parser source")) {
				t.Fatal("original sourced meaning was replaced", delivered)
			}
			out, err = run("sensitive.go", "protected-write")
			state, readErr := policies.Read(ctx, f.last.Engine.Lifecycle)
			if err != nil || readErr != nil || !out.Complete || len(state.Questions) != 1 || nativeCalls != 3 || writeAttempts != 2 {
				t.Fatal("applicable original answer failed reuse", out, err, readErr, state)
			}
			content, _ := os.ReadFile(filepath.Join(f.dir, "sensitive.go"))
			if string(content) != "original sensitive.go" {
				t.Fatal("denied original source mutated", string(content))
			}
			// The later local selection cannot erase original CI/no-local-broad authority.
			calls := 0
			broker := &ValidationBroker{Config: loader, Repository: runtime.Repository, Directory: f.dir, Operations: []ValidationOperation{{ID: "broad", Revision: "fixture-v1", Kind: BroadSuite, Effect: ValidationReadOnly, Paths: []string{"sensitive.go"}, Execute: func(context.Context) (value.Map, error) { calls++; return value.Map{"ran": true}, nil }}}}
			for _, effect := range []ValidationEffect{ValidationSourceWrite, ValidationReadOnly} {
				id := "targeted-write"
				if effect == ValidationReadOnly {
					id = "targeted-read"
				}
				changes := []policies.Change(nil)
				if effect == ValidationSourceWrite {
					changes = []policies.Change{{Path: "sensitive.go", Kind: "modify", Before: value.Hash([]byte("original sensitive.go")), After: value.Hash([]byte("proposed sensitive.go")), BeforeMode: 0600, AfterMode: 0600}}
				}
				broker.Operations = append(broker.Operations, ValidationOperation{Changes: changes, ID: id, Revision: "fixture-v1", Kind: TargetedTest, Effect: effect, Paths: []string{"sensitive.go"}, Tests: []SelectedTest{{Path: "sensitive.go", Name: "TestFixture"}}, Execute: func(context.Context) (value.Map, error) { calls++; return value.Map{"ran": true}, nil }})
			}
			// Use the actual Runtime handoff, including the independent decision
			// selector needed to revalidate consumed semantic evidence before edits.
			runtime.Validation = broker
			tools, err := runtime.RepositoryToolsContext(ctx, true, prepared)
			if err != nil {
				t.Fatal(err)
			}
			policy, err := validationTool(t, tools, "validation_policy").Execute(ctx, json.RawMessage(`{}`))
			if err != nil || value.Obj(policy)["broad_validation"] != "ci" {
				t.Fatal("validation routing erased original sourced restriction", policy, err)
			}
			if _, err = runValidation(validationTool(t, tools, "run_validation"), "broad"); err == nil || calls != 0 {
				t.Fatal("later validation profile bypassed original CI constraint", err, calls)
			}
			if _, err = runValidation(validationTool(t, tools, "run_validation"), "targeted-write"); err == nil || !strings.Contains(err.Error(), "binding human gate original-sensitive") || calls != 0 {
				t.Fatal("validation source effect ignored original path gate", err, calls)
			}
			if _, err = runValidation(validationTool(t, tools, "run_validation"), "targeted-read"); err != nil || calls != 1 {
				t.Fatal("original CI restriction blocked permitted targeted work", err, calls)
			}
			runtime.Validation = nil
			// A later independent policy remains restrictive alongside the original.
			if laterPolicy != nil {
				paths := []string{"later.go"}
				later := prepared
				later.Binding = &StageBinding{Paths: &paths}
				later.sourceFiles = nil
				later, err = runtime.RefreshDecisionContext(ctx, later)
				if err != nil {
					t.Fatal(err)
				}
				tools, err = runtime.RepositoryToolsContext(ctx, true, later)
				if err != nil {
					t.Fatal(err)
				}
				_, err = validationTool(t, tools, "write_file").Execute(ctx, json.RawMessage(`{"path":"later.go","content":"forbidden"}`))
				if err == nil || !strings.Contains(err.Error(), "binding human gate user-gate") {
					t.Fatal("original authority replaced later constraints", err)
				}
			}
			after, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
			if !value.Equal(before["tasks"], after["tasks"]) || !value.Equal(before["go_issue_alternatives"], after["go_issue_alternatives"]) {
				t.Fatal("PR association/authority checks reset originals or allowances")
			}
			// Previously delivered capabilities retain original stop authority too.
			paths := []string{"independent.go"}
			independent := prepared
			independent.Binding = &StageBinding{Paths: &paths}
			independent.sourceFiles = nil
			independent, err = runtime.RefreshDecisionContext(ctx, independent)
			if err != nil {
				t.Fatal(err)
			}
			unrelated, err := runtime.RepositoryToolsContext(ctx, true, independent)
			if err != nil {
				t.Fatal(err)
			}
			writer := validationTool(t, unrelated, "write_file")
			raw, _ := json.Marshal(value.Map{"path": "independent.go", "content": "allowed unrelated edit", "expected_sha256": value.Hash([]byte("original independent.go"))})
			if _, err = writer.Execute(ctx, raw); err != nil {
				t.Fatal("original scoped gate blocked authorized unrelated source effect", err)
			}
			if err = f.last.Engine.Lifecycle.Transition(ctx, "canceled"); err != nil {
				t.Fatal(err)
			}
			raw, _ = json.Marshal(value.Map{"path": "independent.go", "content": "forbidden after stop", "expected_sha256": value.Hash([]byte("allowed unrelated edit"))})
			if _, err = writer.Execute(ctx, raw); err == nil || !strings.Contains(err.Error(), "stop prevents") {
				t.Fatal("held PR capability ignored original workflow stop", err)
			}
			unchanged, _ := os.ReadFile(filepath.Join(f.dir, "independent.go"))
			if string(unchanged) != "allowed unrelated edit" {
				t.Fatal("stop failed before effect", string(unchanged))
			}
			retained := mustRetainedDevelopment(t, f)
			if !value.Equal(retained.SelectedPolicies, original.SelectedPolicies) || !value.Equal(retained.SelectedValidation, original.SelectedValidation) || retained.Request != original.Request {
				t.Fatal("original admission was replaced")
			}
		})
	}
}
