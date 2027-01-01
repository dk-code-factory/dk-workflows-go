package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestDevelopmentConsumedProofCannotChangeDuringActualPRSDKAssignment(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	f := newIssueAlternativeFixture(t)
	// This original gate does not cover parser.go; absent pin enforcement the
	// delivered write and targeted validation callbacks would both be eligible.
	f.policy = &policies.Policy{ID: "other-source", Source: policies.Source{Kind: "request", Quote: "Ask before implementation changes."}, Instruction: "Ask before implementation changes.", Scope: policies.Scope{Modes: []string{"implementation"}, Paths: []decisions.Selector{{Kind: "file", Path: "other.go"}}}, Interpretation: "structured"}
	if err := os.WriteFile(filepath.Join(f.dir, "parser.go"), []byte("original parser"), 0600); err != nil {
		t.Fatal(err)
	}
	status, err := f.run(nil)
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	proofA, err := f.last.developmentProof(ctx)
	if err != nil {
		t.Fatal(err)
	}
	oldComparison, err := f.last.Engine.Lifecycle.Outcome(value.Map{"result": value.Obj(value.Obj(proofA["stages"])["comparison-0"])["result"]})
	if err != nil {
		t.Fatal(err)
	}
	m := f.manager()
	if _, err = m.LinkDevelopmentPR(ctx, f.id, "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	f.bound = true
	treeBefore, err := tasks.Git(ctx, f.dir, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		t.Fatal(err)
	}
	loader := config.Loader{Locations: f.loc}
	validation := &config.ValidationOptions{BroadLocation: "ci"}
	selected, err := loader.Validation("github.com/o/r", "", validation)
	if err != nil {
		t.Fatal(err)
	}
	entered, release, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	signalEntered := sync.OnceFunc(func() { close(entered) })
	type result struct {
		out Outcome
		err error
	}
	finished := make(chan result, 1)
	type attempt struct {
		runtime                 *Runtime
		control                 *tasks.Workflow
		root, leaf              string
		calls, validationCalls  int
		prepared                Request
		payload                 value.Map
		writeErr, validationErr error
	}
	ciAttempt := 1
	makeAttempt := func(root string, hold bool) *attempt {
		a := &attempt{root: root, leaf: root + "/own_pr/0"}
		control, e := tasks.CreateWorkflow(ctx, f.loc, root, f.dir)
		if e != nil {
			t.Fatal(e)
		}
		a.control = control
		runtime := &Runtime{Locations: f.loc, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: f.dir, API: f.api()}
		baseAPI := runtime.API
		runtime.API = issueAlternativeAPI(func(ctx context.Context, method, path string, body value.Map) (any, error) {
			checks, runs, jobs := fixtureRound(f.tip, ciAttempt, false)
			switch {
			case strings.Contains(path, "/comments?") || strings.Contains(path, "/reviews?"):
				return []any{}, nil
			case path == "graphql" && strings.Contains(value.String(body["query"]), "reviewThreads"):
				return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": runtime.PR, "headRefOid": f.tip, "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
			case strings.Contains(path, "/check-runs?"):
				return value.Map{"total_count": len(checks), "check_runs": checks}, nil
			case strings.HasPrefix(path, "repos/o/r/actions/runs?"):
				return value.Map{"total_count": len(runs), "workflow_runs": runs}, nil
			case strings.HasPrefix(path, "repos/o/r/actions/runs/11/jobs?"):
				return value.Map{"total_count": len(jobs), "jobs": jobs}, nil
			}
			return baseAPI.Call(ctx, method, path, body)
		})
		a.runtime = runtime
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
			if r.ID == a.leaf {
				a.prepared = r
			}
			return nil
		}
		runtime.Validation = &ValidationBroker{Config: loader, Repository: runtime.Repository, Directory: f.dir, ReuseContract: "offline registered fixture v1", Operations: []ValidationOperation{{ID: "probe", Revision: "fixture-v1", Kind: TargetedTest, Effect: ValidationReadOnly, Paths: []string{"parser.go"}, Tests: []SelectedTest{{Path: "parser.go", Name: "TestFixture"}}, Execute: func(context.Context) (value.Map, error) { a.validationCalls++; return value.Map{"complete": true}, nil }}}}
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
			if payload["assignment"] == a.leaf {
				a.calls++
				a.payload = payload
				if hold {
					signalEntered()
					select {
					case <-release:
					case <-ctx.Done():
						return agents.Response{}, ctx.Err()
					}
					raw, _ := json.Marshal(value.Map{"path": "parser.go", "content": "forbidden stale edit", "expected_sha256": value.Hash([]byte("original parser"))})
					_, a.writeErr = validationTool(t, native.Agent.Tools, "write_file").Execute(ctx, raw)
					_, a.validationErr = validationTool(t, native.Agent.Tools, "run_validation").Execute(ctx, json.RawMessage(`{"operation":"probe"}`))
				} else {
					if _, e = validationTool(t, native.Agent.Tools, "run_validation").Execute(ctx, json.RawMessage(`{"operation":"probe"}`)); e != nil {
						return agents.Response{}, e
					}
				}
			}
			raw, _ := value.Canonical(completionFixtureReport(report))
			return agents.Response{Text: string(raw)}, nil
		})
		runtime.Engine = &Engine{Config: loader, Repository: runtime.Repository, Worker: worker, Lifecycle: control, ExecutionIdentity: "offline linked proof pin v1"}
		runtime.Engine.Freshness = func(ctx context.Context, r Request) (tasks.Capture, error) {
			current, e := runtime.RefreshConsumedContext(ctx, r)
			if e != nil {
				return tasks.Capture{}, e
			}
			return worker.continuationCapture(ctx, current, "offline bounded native tools v1", filepath.Join(f.runtime, ".universal-runtime"))
		}
		runtime.DecisionWorker = &DecisionInvestigator{Base: worker, Locations: f.loc, Directory: f.dir, API: f.api(), Start: tasks.StartOptions{Run: root, Cycle: root}}
		runtime.Bind()
		return a
	}
	run := func(a *attempt) (Outcome, error) {
		fix := repairPlan(a.root, []any{value.Map{"instructions": "Perform bounded parser implementation analysis", "role": "implementation", "required": true}}).Invocation
		paths := []string{"parser.go"}
		return a.runtime.Engine.Execute(ctx, Request{ID: a.root, Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-iter", Options: value.Map{"routes": value.Map{"own_pr": fix}}}, Inputs: value.Map{}, Binding: &StageBinding{Paths: &paths}, Validation: validation, ValidationProfile: &selected})
	}
	a := makeAttempt(tasks.ID(), true)
	go func() { defer close(joined); out, e := run(a); finished <- result{out, e} }()
	t.Cleanup(func() {
		cancel()
		unblock()
		select {
		case <-joined:
		case <-time.After(5 * time.Second):
			t.Error("held linked workflow did not join")
		}
	})
	select {
	case <-entered:
	case early := <-finished:
		t.Fatal("held workflow returned before native assignment launch", early.out, early.err)
	case <-ctx.Done():
		t.Fatal("held semantic assignment did not launch", ctx.Err())
	}
	if !value.Equal(value.Obj(value.Obj(a.payload["inputs"])["development_alternatives"])["proof"], proofA) {
		t.Fatal("held assignment did not consume A", a.payload)
	}
	// A separate owner of the original workflow explicitly refreshes and settles
	// B while the PR's native assignment and its delivered tools remain held.
	f.body += "\n- [ ] Add streaming parser requirement"
	f.designA = "Use a streaming state machine for the new requirement"
	status, err = f.run(&tasks.Continuation{Retry: true})
	if err != nil {
		t.Fatal(err)
	}
	q := value.Obj(issueAlternativesReport(status)["question"])
	if q["id"] == nil {
		t.Fatal("material reassessment did not require explicit choice", status)
	}
	f.answer(q, "a")
	status, err = f.run(&tasks.Continuation{})
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	proofB, err := f.last.developmentProof(ctx)
	if err != nil || value.Equal(proofA, proofB) {
		t.Fatal("original owner did not settle distinct B", proofB, err)
	}
	current, err := a.runtime.DevelopmentAlternatives(ctx)
	if err != nil || !value.Equal(current["proof"], proofB) {
		t.Fatal("B was not valid current evidence", current, err)
	}
	if _, err = a.runtime.RefreshConsumedContext(ctx, a.prepared); err == nil || !strings.Contains(err.Error(), "consumed development alternatives changed") {
		t.Fatal("capture silently replaced consumed A with B", err)
	}
	if _, err = a.runtime.RepositoryToolsContext(ctx, true, a.prepared); err == nil || !strings.Contains(err.Error(), "consumed development alternatives changed") {
		t.Fatal("tool refresh silently replaced consumed A with B", err)
	}
	unblock()
	var stale result
	select {
	case stale = <-finished:
	case <-ctx.Done():
		t.Fatal("held assignment did not finish", ctx.Err())
	}
	if stale.err == nil || stale.out.Complete || !strings.Contains(stale.err.Error(), "consumed development alternatives changed") || a.calls != 1 || a.validationCalls != 0 {
		t.Fatal("stale native outcome or validation effect accepted", stale.out.State, stale.err, a.calls, a.validationCalls)
	}
	for _, e := range []error{a.writeErr, a.validationErr} {
		if e == nil || !strings.Contains(e.Error(), "consumed development alternatives changed") {
			t.Fatal("held capability did not enforce consumed proof pin", e)
		}
	}
	content, _ := os.ReadFile(filepath.Join(f.dir, "parser.go"))
	if string(content) != "original parser" {
		t.Fatal("stale write reached source", string(content))
	}
	treeAfter, err := tasks.Git(ctx, f.dir, "status", "--porcelain", "--untracked-files=all")
	if err != nil || !bytes.Equal(treeBefore, treeAfter) {
		t.Fatal("scenario depended on PR tree movement", err, string(treeAfter))
	}
	controlA, _ := storage.Read(filepath.Join(a.control.Root, "control.json"))
	rowA := value.Obj(value.Obj(controlA["tasks"])[a.leaf])
	originalA, err := a.control.Outcome(rowA)
	if err != nil || rowA["state"] == "succeeded" {
		t.Fatal("stale result became a successful checkpoint", rowA, err)
	}
	if err = a.control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if out, e := run(a); e == nil || out.Complete || a.calls != 1 {
		t.Fatal("normal restart replayed stale native assignment", out.State, e, a.calls)
	}
	afterA, _ := storage.Read(filepath.Join(a.control.Root, "control.json"))
	if !value.Equal(controlA["tasks"], afterA["tasks"]) {
		t.Fatal("stale resume reset task/budget evidence")
	}
	// A new explicitly scoped PR assignment can consume B. The old blocked A
	// task/control remains intact; no identity or allowance is reset to rerun it.
	// Complete a same-head CI rerun before admitting another implementation
	// owner; proof replacement alone does not authorize another CI repair round.
	ciAttempt++
	b := makeAttempt(tasks.ID(), false)
	out, err := run(b)
	if err != nil || !out.Complete || b.calls != 1 || b.validationCalls != 1 {
		t.Fatal("fresh correctly bound B work blocked", out.State, err, b.calls, b.validationCalls)
	}
	if !value.Equal(value.Obj(value.Obj(b.payload["inputs"])["development_alternatives"])["proof"], proofB) {
		t.Fatal("fresh assignment did not consume B")
	}
	controlB, _ := storage.Read(filepath.Join(b.control.Root, "control.json"))
	rowB := value.Obj(value.Obj(controlB["tasks"])[b.leaf])
	nativeB, err := b.control.Outcome(rowB)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	out, err = run(b)
	if err != nil || !out.Complete || b.calls != 1 || b.validationCalls != 1 {
		t.Fatal("valid B restart repeated native/effect work", out.State, err, b.calls, b.validationCalls)
	}
	reuseB, _ := storage.Read(filepath.Join(b.control.Root, "control.json"))
	if !value.Equal(controlB["tasks"], reuseB["tasks"]) {
		t.Fatal("B restart reset accepted checkpoint/budget")
	}
	sameB, e := b.control.Outcome(rowB)
	if e != nil || !bytes.Equal(nativeB, sameB) {
		t.Fatal("B restart changed original outcome", e)
	}
	sameA, e := a.control.Outcome(rowA)
	if e != nil || !bytes.Equal(originalA, sameA) {
		t.Fatal("fresh B changed old rejected A result", e)
	}
	originalControl, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	assessment := value.Obj(value.Obj(originalControl["tasks"])[f.id+"/issue-alternatives/assessment"])
	if value.Int(assessment["retries"]) != 1 || len(value.List(assessment["attempts"])) == 0 {
		t.Fatal("original reassessment reset consumed budget/history", assessment)
	}
	sameComparison, e := f.last.Engine.Lifecycle.Outcome(value.Map{"result": value.Obj(value.Obj(proofA["stages"])["comparison-0"])["result"]})
	if e != nil || !bytes.Equal(oldComparison, sameComparison) {
		t.Fatal("B replaced immutable original A alternatives", e)
	}
}
