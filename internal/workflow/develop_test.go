package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type issueAlternativeFixture struct {
	move                               string
	originless                         bool
	bound                              bool
	tip                                string
	sibling                            bool
	pending                            bool
	t                                  *testing.T
	loc                                storage.Locations
	dir, runtime, id, body, fail, mode string
	calls                              map[string]int
	last                               *Runtime
	observed                           map[string]value.Map
}

func newIssueAlternativeFixture(t *testing.T) *issueAlternativeFixture {
	t.Helper()
	f := &issueAlternativeFixture{t: t, loc: storage.Locations{Home: t.TempDir()}, dir: t.TempDir(), runtime: t.TempDir(), body: "Implement parser\n- [ ] Preserve bytes", mode: "semi-manual", calls: map[string]int{}, observed: map[string]value.Map{}}
	for _, args := range [][]string{{"init"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
		if _, err := tasks.Git(context.Background(), f.dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"branch", "-M", "main"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "fixture base"}} {
		if _, err := tasks.Git(context.Background(), f.dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	tip, err := tasks.Git(context.Background(), f.dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	f.tip = strings.TrimSpace(string(tip))
	if err := storage.Atomic(filepath.Join(f.runtime, ".universal-runtime"), []byte("universal-ai-sdk-native-v2\n")); err != nil {
		t.Fatal(err)
	}
	return f
}

type issueAlternativeAPI func(context.Context, string, string, value.Map) (any, error)

func (f issueAlternativeAPI) Call(ctx context.Context, m, p string, b value.Map) (any, error) {
	return f(ctx, m, p, b)
}
func (f *issueAlternativeFixture) api() github.API {
	return issueAlternativeAPI(func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			return nil, errors.New("fixture prohibits external mutations")
		}
		switch path {
		case "repos/o/r":
			return value.Map{"default_branch": "main"}, nil
		case "repos/o/r/issues/7":
			return value.Map{"number": 7, "html_url": "https://github.com/o/r/issues/7", "title": "Parser", "body": f.body, "updated_at": "2026-12-14T00:00:00Z"}, nil
		case "repos/o/r/pulls/9":
			return value.Map{"number": 9, "html_url": "https://github.com/o/r/pull/9", "state": "open", "draft": true, "merged": false, "user": value.Map{"id": 7}, "head": value.Map{"sha": "head", "ref": "topic", "repo": value.Map{"full_name": "o/r"}}, "base": value.Map{"sha": "base", "ref": "main", "repo": value.Map{"full_name": "o/r"}}}, nil
		case "repos/o/r/git/ref/heads/main":
			if f.bound {
				return value.Map{"object": value.Map{"sha": f.tip}}, nil
			}
			return value.Map{"object": value.Map{"sha": "base"}}, nil
		case "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": "head"}}, nil
		case "user":
			return value.Map{"id": 7}, nil
		}
		if strings.HasPrefix(path, "repos/o/r/pulls?state=all") {
			return []any{}, nil
		}
		return nil, fmt.Errorf("unexpected fixture read %s", path)
	})
}
func issueAssessment() value.Map {
	return value.Map{"purpose": "parser behavior", "scope": "whole issue", "rationale": "feature", "work_type": "feature", "mandatory_constraints": []any{"preserve bytes"}, "rubrics": []any{value.Map{"id": "whole", "scope": "whole issue", "rationale": "behavior", "evidence": []any{"issue:7"}, "work_type": "feature", "weights": value.Map{"quality": 100}, "anchors": value.Map{"quality": value.Map{"0": "unsupported", "50": "partial", "100": "verified"}}}}}
}
func issueSolution(id, kind string, rating int) value.Map {
	m := value.Map{"id": id, "kind": kind, "production_loc": value.Map{"min": 1, "expected": 2, "max": 3, "reason": "bounded"}, "complexity": 10, "intrusiveness": 10, "feasible": true, "recommended": true, "material_doubts": []any{}, "evidence": []any{"issue:7"}, "ratings": value.Map{"quality": rating}, "rating_evidence": value.Map{"quality": "preserves mandatory requirements"}}
	for _, k := range []string{"approach", "components", "pros", "cons", "handled_edges", "unhandled_edges", "complexity_reason", "intrusiveness_reason", "feasibility_reason", "recommendation_reason"} {
		m[k] = "evidence for " + k
	}
	return m
}
func (f *issueAlternativeFixture) manager() *plugin.Manager {
	f.t.Helper()
	path, _ := (config.Loader{Locations: f.loc}).ScopePath("")
	if err := storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-issue-alternatives": value.Map{"options": value.Map{"selection": value.Map{"mode": f.mode}}}}}); err != nil {
		f.t.Fatal(err)
	}
	m, err := plugin.New(context.Background(), f.loc, func(context.Context, string, plugin.Input) (value.Map, error) {
		return nil, errors.New("unrelated runner")
	})
	if err != nil {
		f.t.Fatal(err)
	}
	m.GitHub = func(string, string) github.API { return f.api() }
	m.DevelopmentRunner = func(ctx context.Context, id string, in plugin.Input) (value.Map, error) {
		f.id = id
		control, err := tasks.OpenWorkflow(f.loc, id, in.Directory)
		if err != nil {
			return nil, err
		}
		w := &SDKWorker{Provider: agents.Codex, Model: "gpt-fixture", Directory: in.Directory, Config: config.Loader{Locations: f.loc}, Repository: in.SelectedDevelopment.Repository}
		w.OnResult = w.RecordResult
		w.AssignmentSetup = func(ctx context.Context, p agents.Provider, r Request) (map[string]any, string, error) {
			return InstallAssignment(ctx, f.runtime, p, r, w.Config, w.Repository, "")
		}
		w.AssignmentReader = func(name string) (agents.Tool, error) { return AssignmentReader(f.runtime, name) }
		w.Backend = leafBackend(func(_ context.Context, native agents.Request) (agents.Response, error) {
			payload, err := value.Object([]byte(native.Prompt[strings.IndexByte(native.Prompt, '{'):]))
			if err != nil {
				return agents.Response{}, err
			}
			assignment := value.String(payload["assignment"])
			f.calls[assignment]++
			f.observed[assignment] = payload
			inputs := value.Obj(payload["inputs"])
			report := value.Map{"complete": true, "findings": []any{}, "evidence": []any{"issue:7"}}
			switch {
			case payload["role"] == "repository-decision-plan-areas":
				report["areas"] = []any{}
			case payload["role"] == "repository-decision-discover" || payload["role"] == "repository-decision-maintenance":
				report["candidates"] = []any{}
			case payload["role"] == "repository-decision-semantic-search":
				report["matched_ids"] = []any{}
			case strings.HasSuffix(assignment, "/assessment"):
				report = value.Merge(report, issueAssessment())
			case strings.Contains(assignment, "/comparison-"):
				report = value.Merge(report, value.Map{"rubric": "whole", "target_revision": inputs["target_revision"], "alternative_coverage": "all materially distinct whole-problem approaches", "solutions": []any{issueSolution("a", "alternative", 90), issueSolution("b", "smallest", 60)}})
			case strings.Contains(assignment, "/selection-"):
				var choice any = "a"
				if f.mode == "manual" || f.pending {
					choice = nil
				}
				report = value.Merge(report, value.Map{"mode": "auto", "choice": choice, "confident": !f.pending, "sensitivity": "stable under LOC and complexity uncertainty", "reason": "clear quality advantage", "rejection_reasons": value.Map{"b": "weaker edge coverage"}})
			case strings.Contains(assignment, "/resolution-"):
				answer := value.Obj(inputs["answer"])
				reject := "b"
				if answer["choice"] == "b" {
					reject = "a"
				}
				report = value.Merge(report, value.Map{"mode": "manual", "choice": answer["choice"], "user_source": answer["user_source"], "reason": "scoped user choice", "rejection_reasons": value.Map{reject: "explicitly rejected"}, "evidence": []any{answer["user_source"]}})
			}
			if f.fail != "" && strings.HasSuffix(assignment, f.fail) {
				report["complete"] = false
			}
			if f.move != "" && strings.HasSuffix(assignment, f.move) {
				f.body += "\n- [ ] Changed during assessment"
			}
			report = completionFixtureReport(report)
			raw, _ := value.Canonical(report)
			return agents.Response{Text: string(raw)}, nil
		})
		e := &Engine{Config: w.Config, Repository: w.Repository, Worker: w, Lifecycle: control, ExecutionIdentity: "offline development v1"}
		e.Freshness = func(ctx context.Context, r Request) (tasks.Capture, error) {
			return w.continuationCapture(ctx, r, "offline bounded tools v1", filepath.Join(f.runtime, ".universal-runtime"))
		}
		r := &Runtime{Engine: e, Locations: f.loc, Repository: w.Repository, Directory: in.Directory, API: f.api()}
		if f.bound {
			r.DecisionWorker = &DecisionInvestigator{Base: w, Locations: f.loc, Directory: in.Directory, API: f.api(), Start: tasks.StartOptions{Run: id, Cycle: id}}
			r.Bind()
		}
		f.last = r
		if f.sibling {
			if _, err = e.execute(ctx, Request{ID: id + "/unrelated", Invocation: config.Invocation{Instructions: "independent bounded analysis"}, Role: "reviewer"}, nil); err != nil {
				return nil, err
			}
		}
		out, runErr := r.Develop(ctx, Request{ID: id, Invocation: config.Invocation{Skill: config.DevelopSkill, Instructions: in.Request, Agent: in.Agent}, Inputs: in.Inputs, Validation: in.Validation, ValidationProfile: in.SelectedValidation, DecisionPolicies: in.SelectedPolicies}, func(ctx context.Context) (value.Map, error) {
			return plugin.CurrentDevelopment(ctx, f.loc, id, f.api())
		})
		if err = control.Transition(context.WithoutCancel(ctx), "blocked"); err != nil {
			return nil, errors.Join(runErr, err)
		}
		raw, _ := json.Marshal(out)
		result, _ := value.Object(raw)
		return result, runErr
	}
	return m
}
func (f *issueAlternativeFixture) run(c *tasks.Continuation) (value.Map, error) {
	f.t.Helper()
	m := f.manager()
	defer m.Close(context.Background())
	var accepted value.Map
	var err error
	if c == nil {
		request, issue := "Implement https://github.com/o/r/issues/7. Ask before implementation changes.", "https://github.com/o/r/issues/7"
		if f.originless {
			request, issue = "Repair parser. Ask before implementation changes.", ""
		}
		accepted, err = m.Start(context.Background(), plugin.Input{Skill: config.DevelopSkill, Request: request, Directory: f.dir, Inputs: value.Map{"large": json.Number("9007199254740993")}, Validation: &config.ValidationOptions{BroadLocation: "ci", Constraints: []string{"no_local_broad"}}, DecisionPolicies: &policies.Admission{Policies: []policies.Policy{{ID: "implementation", Source: policies.Source{Kind: "request", Quote: "Ask before implementation changes."}, Instruction: "Ask before implementation changes.", Scope: policies.Scope{Modes: []string{"implementation"}}, Interpretation: "structured"}}}, Development: &plugin.DevelopmentOptions{Issue: issue, LinkPR: true}})
	} else {
		accepted, err = m.Resume(context.Background(), f.id, *c)
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for accepted["state"] == "queued" || accepted["state"] == "running" {
		accepted, err = m.Wait(ctx, value.String(accepted["id"]), time.Second)
		if err != nil {
			return nil, err
		}
	}
	return accepted, nil
}

func TestIssueAlternativesControllerVerifiedPrerequisiteAndRestart(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	if status["state"] != "blocked" || report["prerequisite"] != "implementation" || report["implementation_prerequisite_verified"] != true {
		t.Fatal(status)
	}
	before, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	assessmentRow := value.Obj(value.Obj(before["tasks"])[f.id+"/issue-alternatives/assessment"])
	immutableBefore, err := f.last.Engine.Lifecycle.Outcome(assessmentRow)
	if err != nil {
		t.Fatal(err)
	}
	original := value.Clone(status["development"])
	status, err = f.run(&tasks.Continuation{})
	if err != nil || f.calls[f.id+"/issue-alternatives/assessment"] != 1 || f.calls[f.id+"/issue-alternatives/selection-0"] != 1 {
		t.Fatal(status, err, f.calls)
	}
	if !value.Equal(status["development"], original) {
		t.Fatal("original admission changed")
	}
	m := f.manager()
	linked, err := m.LinkDevelopmentPR(context.Background(), f.id, "https://github.com/o/r/pull/9")
	m.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := Runtime{Locations: f.loc, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: f.dir, API: f.api()}
	history, err := r.DevelopmentAlternatives(context.Background())
	if err != nil || value.Obj(history["origin"])["request"] != f.id || !value.Equal(value.Obj(history["proof"])["choices"], value.Map{"whole": "a"}) {
		t.Fatal(history, err)
	}
	if linked["pr"] != "" || !value.Equal(linked["development"], original) {
		t.Fatal("PR link rewrote original")
	}
	after, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	immutableAfter, err := f.last.Engine.Lifecycle.Outcome(assessmentRow)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(immutableBefore, immutableAfter) || !value.Equal(before["tasks"], after["tasks"]) {
		t.Fatal("reopen migrated native originals or renewed task allowances")
	}
	var exact Outcome
	if err = decodeOutcome(immutableAfter, &exact); err != nil {
		t.Fatal(err)
	}
	weight := value.Obj(value.Obj(value.List(exact.Report["rubrics"])[0])["weights"])["quality"]
	if _, ok := weight.(json.Number); !ok || weight != json.Number("100") {
		t.Fatal("retained rubric weight lost integer fidelity", weight)
	}
	if !value.Equal(before["go_issue_alternatives"], after["go_issue_alternatives"]) {
		t.Fatal("restart/link changed original choices")
	}
	// The actual ownership router delivers the linked evidence to iteration's
	// semantic child. No detached proof loader substitutes for this boundary.
	var delivered value.Map
	r.API = f.api()
	r.Engine = &Engine{Config: config.Loader{Locations: f.loc}, Repository: r.Repository, Worker: workerFunc(func(_ context.Context, child Request) (Outcome, error) {
		delivered = value.Obj(child.Inputs["development_alternatives"])
		return Outcome{ID: child.ID, Complete: true, Report: value.Map{"complete": true}}, nil
	})}
	out, err := r.route(context.Background(), Request{ID: tasks.ID(), Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-iter", Options: value.Map{"routes": value.Map{"own_pr": value.Map{"skill": "dk-workflows:dk-commit-message"}}}}})
	if err != nil || !out.Complete || !value.Equal(delivered, history) {
		t.Fatal("iteration lost original alternatives", out, err, delivered)
	}
	// Before a supported edit controller exists, an enabled bounded implementation
	// assignment can pass the prerequisite and execute with read-only tools.
	ctx := context.Background()
	control := f.last.Engine.Lifecycle
	if err = control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err = control.Admit(ctx, value.String(after["identity"])); err != nil {
		t.Fatal(err)
	}
	implementation := Request{ID: f.id + "/implementation", Invocation: config.Invocation{Instructions: "bounded implementation analysis"}, Role: "implementation"}
	without := *f.last.Engine
	without.DevelopmentGate = nil
	if _, err = without.prepareLeaf(ctx, implementation); err == nil {
		t.Fatal("missing Go gate allowed bypass")
	}
	out, err = f.last.Engine.execute(ctx, implementation, nil)
	if err != nil || !out.Complete || f.calls[implementation.ID] != 1 {
		t.Fatal("verified prerequisite did not release enabled assignment", out, err, f.calls)
	}
	control.Transition(ctx, "blocked")
	f.body += "\n- [ ] Additional behavior"
	if _, err = r.DevelopmentAlternatives(ctx); err == nil {
		t.Fatal("actual PR consumption accepted changed issue requirements")
	}
}

func TestIssueAlternativesOriginlessLinkAndUncertainReceipt(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.originless = true
	if _, err := tasks.Git(context.Background(), f.dir, "remote", "remove", "origin"); err != nil {
		t.Fatal(err)
	}
	status, err := f.run(nil)
	if err != nil || value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	original := value.Clone(status["development"])
	policiesBefore := value.Clone(status["decision_policies"])
	store, err := tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/9", f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BindDevelopment(context.Background(), f.id, value.String(value.Obj(original)["repository"])); err != nil {
		t.Fatal(err)
	}
	r := Runtime{Locations: f.loc, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: f.dir, API: f.api()}
	if _, err = r.DevelopmentAlternatives(context.Background()); err == nil {
		t.Fatal("pending local association intent granted iteration access")
	}
	m := f.manager()
	linked, err := m.LinkDevelopmentPRToRepository(context.Background(), f.id, r.PR, r.Repository)
	m.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	history, err := r.DevelopmentAlternatives(context.Background())
	if err != nil || value.Obj(history["origin"])["repository"] != value.Obj(original)["repository"] {
		t.Fatal(history, err)
	}
	if !value.Equal(linked["development"], original) {
		t.Fatal("originless proof association rewrote admission")
	}
	m = f.manager()
	after, err := m.StatusContext(context.Background(), f.id)
	m.Close(context.Background())
	if err != nil || !value.Equal(after["decision_policies"], policiesBefore) {
		t.Fatal("originless association changed original policy authority", after, err)
	}
}

func TestIssueAlternativesBoundRuntimePreservesRepositoryPreparation(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.bound = true
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	if value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] != true {
		t.Fatal(status)
	}
	prepared := f.observed[f.id+"/issue-alternatives/assessment"]
	if value.Obj(prepared["inputs"])["repository_decisions"] == nil {
		t.Fatal("bound runtime bypassed repository preparation", prepared)
	}
	parameters := value.Obj(value.Obj(prepared["inputs"])["parameters"])
	if parameters["large"] != json.Number("9007199254740993") || prepared["decision_policy_profile"] == nil || value.Obj(prepared["validation_profile"])["broad_location"] != "ci" {
		t.Fatal("bound assignment lost structured parameters or original authority", prepared)
	}
	if status, err = f.run(&tasks.Continuation{}); err != nil || f.calls[f.id+"/issue-alternatives/assessment"] != 1 {
		t.Fatal("prepared restart repeated assessment", status, err, f.calls)
	}
}

func TestIssueAlternativesAutomaticUncertaintyDoesNotPrompt(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.mode = "automatic"
	f.pending = true
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	if report["prerequisite"] != "selection" || report["question"] != nil || status["alternatives_questions"] != nil || report["implementation_prerequisite_verified"] == true {
		t.Fatal("automatic uncertainty prompted or released implementation", status)
	}
}

func TestIssueAlternativesControllerSourcedSelectionAndApplicableReuse(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.mode = "manual"
	f.sibling = true
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	report := value.Obj(value.Obj(status["result"])["report"])
	q := value.Obj(report["question"])
	if q["id"] == nil || report["prerequisite"] != "selection" {
		t.Fatal(status)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil || f.calls[f.id+"/issue-alternatives/selection-0"] != 1 {
		t.Fatal(status, err)
	}
	m := f.manager()
	if _, err = m.Answer(context.Background(), f.id, policies.Answer{Question: value.String(q["id"]), Governing: "stale", Statement: "Select b", Interpretation: "b"}); err == nil {
		t.Fatal("stale human source became authority")
	}
	var wire bytes.Buffer
	messages := []value.Map{{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": value.Map{"protocolVersion": "2025-03-26", "capabilities": value.Map{}, "clientInfo": value.Map{"name": "offline", "version": "1"}}}, {"jsonrpc": "2.0", "method": "notifications/initialized"}, {"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": value.Map{"name": "answer_workflow", "arguments": value.Map{"id": f.id, "question": q["id"], "governing": q["governing"], "statement": "Select b for the parser", "interpretation": "b"}}}}
	for _, message := range messages {
		json.NewEncoder(&wire).Encode(message)
	}
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defer inputReader.Close()
	defer inputWriter.Close()
	defer outputReader.Close()
	defer outputWriter.Close()
	done := make(chan error, 1)
	go func() { done <- plugin.Serve(ctx, inputReader, outputWriter, m) }()
	wrote := make(chan error, 1)
	go func() { _, err := inputWriter.Write(wire.Bytes()); wrote <- err }()
	decoder := json.NewDecoder(outputReader)
	for {
		var message value.Map
		if err = decoder.Decode(&message); err != nil {
			t.Fatal(err)
		}
		if value.Int(message["id"]) == 2 {
			if value.Obj(message["result"])["isError"] != false {
				t.Fatal("MCP did not retain sourced choice", message)
			}
			break
		}
	}
	inputWriter.Close()
	if err = <-wrote; err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil || value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	status, err = f.run(&tasks.Continuation{})
	if err != nil || f.calls[f.id+"/issue-alternatives/resolution-0"] != 1 {
		t.Fatal("applicable source repeated", status, err, f.calls)
	}
	f.body += "\n- [ ] Handle overflow"
	status, err = f.run(&tasks.Continuation{})
	if err != nil || value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] == true {
		t.Fatal("stale requirements released implementation", status, err)
	}
	status, err = f.run(&tasks.Continuation{Retry: true})
	if err != nil {
		t.Fatal(err)
	}
	report = value.Obj(value.Obj(status["result"])["report"])
	if report["prerequisite"] != "selection" || value.Obj(report["question"])["id"] == q["id"] {
		t.Fatal("changed requirement silently reused settled choice", status)
	}
	control, _ := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	row := value.Obj(value.Obj(control["tasks"])[f.id+"/issue-alternatives/assessment"])
	if value.Int(row["retries"]) != 1 || len(value.List(row["attempts"])) == 0 {
		t.Fatal("reassessment reset budget/history", row)
	}
	if f.calls[f.id+"/unrelated"] != 1 {
		t.Fatal("refresh/choice repeated independent sibling", f.calls)
	}
}

func TestIssueAlternativesInterruptedAndDamagedEvidenceNeverReplay(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"interrupted", "missing native"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			if _, err := f.run(nil); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(f.last.Engine.Lifecycle.Root, "control.json")
			control, _ := storage.Read(path)
			row := value.Obj(value.Obj(control["tasks"])[f.id+"/issue-alternatives/comparison-0"])
			if kind == "interrupted" {
				row["state"] = "running"
				delete(row, "result")
				if err := storage.Write(path, control); err != nil {
					t.Fatal(err)
				}
			} else {
				raw, err := f.last.Engine.Lifecycle.Outcome(row)
				if err != nil {
					t.Fatal(err)
				}
				var out Outcome
				if err = decodeOutcome(raw, &out); err != nil {
					t.Fatal(err)
				}
				root, _ := f.loc.Path("tasks")
				if err = os.Remove(filepath.Join(root, "native-results", value.String(out.NativeEvidence["file"]))); err != nil {
					t.Fatal(err)
				}
			}
			status, err := f.run(&tasks.Continuation{Retry: true})
			if err != nil {
				t.Fatal(err)
			}
			if value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] == true || f.calls[f.id+"/issue-alternatives/assessment"] != 1 || f.calls[f.id+"/issue-alternatives/comparison-0"] != 1 {
				t.Fatal("uncertain/damaged prerequisite replayed or released work", status, f.calls)
			}
		})
	}
}

func TestIssueAlternativesControllerFailuresAndImplementationBypass(t *testing.T) {
	t.Parallel()
	for _, failed := range []string{"/assessment", "/comparison-0", "/selection-0"} {
		t.Run(failed, func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			f.fail = failed
			status, err := f.run(nil)
			if err != nil {
				t.Fatal(err)
			}
			if value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] == true {
				t.Fatal(status)
			}
			if err = f.last.RequireDevelopmentAlternatives(context.Background(), f.id, "forged"); err == nil {
				t.Fatal("incomplete prerequisite admitted implementation")
			}
			_, err = f.last.Engine.prepareLeaf(context.Background(), Request{ID: f.id + "/implementation", Invocation: config.Invocation{Instructions: "implement"}, Role: "implementation"})
			if err == nil {
				t.Fatal("direct implementation bypass admitted")
			}
			_, err = f.last.Engine.prepareLeaf(context.Background(), Request{ID: f.id + "/coding", Invocation: config.Invocation{Instructions: "implement"}, Role: "coding"})
			if err == nil {
				t.Fatal("coding responsibility bypassed alternatives")
			}

			if failed != "/assessment" && f.calls[f.id+"/issue-alternatives/assessment"] != 1 {
				t.Fatal(f.calls)
			}
		})
	}
}

func TestIssueAlternativesRequirementMovementStopsDependents(t *testing.T) {
	t.Parallel()
	f := newIssueAlternativeFixture(t)
	f.move = "/assessment"
	status, err := f.run(nil)
	if err != nil {
		t.Fatal(err)
	}
	if value.Obj(value.Obj(status["result"])["report"])["implementation_prerequisite_verified"] == true || f.calls[f.id+"/issue-alternatives/comparison-0"] != 0 {
		t.Fatal("moving requirements released dependent comparison", status, f.calls)
	}
	if !strings.Contains(value.String(status["error"]), "requirements changed during alternatives stage") {
		t.Fatal(status)
	}
}
