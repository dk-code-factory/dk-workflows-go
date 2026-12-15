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

	"github.com/dk-code-factory/dk-workflows-go/internal/alternatives"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func damagedDevelopmentValues() []struct {
	name string
	raw  any
} {
	return []struct {
		name string
		raw  any
	}{{"null", nil}, {"array", []any{value.Map{"uncertain_prior": "preserve this evidence"}}}, {"scalar", "uncertain prior history"}, {"boolean", false}, {"number", json.Number("17")}}
}
func settledDevelopmentStateFixture(t *testing.T) (*issueAlternativeFixture, value.Map, value.Map) {
	t.Helper()
	f := newIssueAlternativeFixture(t)
	f.sibling = true
	status, err := f.run(nil)
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	proof, err := f.last.developmentProof(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	control, err := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	f.body += "\n- [ ] New requirements after settled a"
	f.winner = "b"
	return f, proof, control
}
func preserveDevelopmentTasks(t *testing.T, f *issueAlternativeFixture, before value.Map, calls any, originals map[string][]byte) {
	t.Helper()
	after, err := storage.Read(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !value.Equal(before["tasks"], after["tasks"]) || !value.Equal(calls, value.Clone(f.calls)) {
		t.Fatal("damage inspection/resume changed tasks, native work, history or allowances", f.calls)
	}
	if !value.Equal(after["foreign_owner_progress"], value.Map{"version": 1, "receipt": "unrelated immutable evidence"}) {
		t.Fatal("foreign progress changed", after["foreign_owner_progress"])
	}
	for id, raw := range originals {
		saved, e := f.last.Engine.Lifecycle.Outcome(value.Obj(value.Obj(after["tasks"])[id]))
		if e != nil || !bytes.Equal(raw, saved) {
			t.Fatal("damaged extension changed original outcome", id, e)
		}
	}
}
func developmentOriginalBytes(t *testing.T, f *issueAlternativeFixture, control value.Map) map[string][]byte {
	t.Helper()
	originals := map[string][]byte{}
	for id, raw := range value.Obj(control["tasks"]) {
		out, err := f.last.Engine.Lifecycle.Outcome(value.Obj(raw))
		if err != nil {
			t.Fatal(err)
		}
		originals[id] = out
	}
	return originals
}

func TestDevelopmentMalformedPresentStatePreservesSettledChoiceAndLockedWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, proof, before := settledDevelopmentStateFixture(t)
	originals := developmentOriginalBytes(t, f, before)
	calls := value.Clone(f.calls)
	// This valid pre-read must not authorize reconstruction if damage appears
	// before the subsequent locked retention transaction.
	if _, err := f.last.developmentProof(ctx); err != nil {
		t.Fatal(err)
	}
	m := f.manager()
	if _, err := m.LinkDevelopmentPR(ctx, f.id, "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	runtime := Runtime{Locations: f.loc, Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/9", Directory: f.dir, API: f.api()}
	cases := damagedDevelopmentValues()
	newer := value.Clone(proof).(value.Map)
	newer["version"] = 2
	hash := value.MustDigest(newer)
	malformed := value.Map{"version": 1}
	malformedHash := value.MustDigest(malformed)
	cases = append(cases, struct {
		name string
		raw  any
	}{"malformed-hashed-proof", value.Map{"history": value.Map{malformedHash: malformed}, "current": malformedHash}})
	cases = append(cases, struct {
		name string
		raw  any
	}{"newer-history", value.Map{"history": value.Map{hash: newer}, "current": hash}}, struct {
		name string
		raw  any
	}{"null-history", value.Map{"history": nil, "current": value.MustDigest(proof)}}, struct {
		name string
		raw  any
	}{"bad-current", value.Map{"history": value.Map{value.MustDigest(proof): proof}, "current": []any{}}})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			control := f.last.Engine.Lifecycle
			if err := control.PolicyControl(ctx, func(m value.Map) error {
				m["go_issue_alternatives"] = tc.raw
				m["foreign_owner_progress"] = value.Map{"version": 1, "receipt": "unrelated immutable evidence"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(control.Root, "control.json")
			damaged, _ := os.ReadFile(path)
			if _, err := f.last.developmentProof(ctx); err == nil {
				t.Fatal("present malformed alternatives became absence")
			}
			if err := f.last.retainDevelopmentProof(ctx, proof); err == nil {
				t.Fatal("writer ignored damage appearing after valid pre-read")
			}
			exact, _ := os.ReadFile(path)
			if !bytes.Equal(damaged, exact) {
				t.Fatal("locked writer overwrote damaged authority")
			}
			if err := f.last.RequireDevelopmentAlternatives(ctx, f.id, value.String(proof["requirements"])); err == nil {
				t.Fatal("independent implementation gate accepted damaged history")
			}
			if _, err := runtime.DevelopmentAlternatives(ctx); err == nil {
				t.Fatal("PR consumer accepted damaged history")
			}
			status, err := f.run(&tasks.Continuation{Retry: true})
			if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] == true || !strings.Contains(value.String(status["error"]), "alternatives") {
				t.Fatal("explicit refresh silently replaced settled a with automatic b", status, err)
			}
			retained, e := storage.Read(path)
			if e != nil || !value.Equal(retained["go_issue_alternatives"], tc.raw) {
				t.Fatal("resume normalized or reconstructed damaged state", e, retained["go_issue_alternatives"])
			}
			preserveDevelopmentTasks(t, f, before, calls, originals)
		})
	}
}

func TestDevelopmentMalformedQuestionCollectionPreservesAuthorityAndBlocksWriters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, proof, before := settledDevelopmentStateFixture(t)
	calls := value.Clone(f.calls)
	originals := developmentOriginalBytes(t, f, before)
	compared, err := f.last.developmentComparison(proof, "whole")
	if err != nil {
		t.Fatal(err)
	}
	cases := damagedDevelopmentValues()
	cases = append(cases, struct {
		name string
		raw  any
	}{"unknown-version-wrapper", value.Map{"version": 2, "questions": value.Map{}}}, struct {
		name string
		raw  any
	}{"malformed-question", value.Map{"prior-answer": value.Map{"answer": "uncertain source"}}})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			control := f.last.Engine.Lifecycle
			if err := control.PolicyControl(ctx, func(m value.Map) error {
				m["go_issue_alternatives_questions"] = tc.raw
				m["foreign_owner_progress"] = value.Map{"version": 1, "receipt": "unrelated immutable evidence"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(control.Root, "control.json")
			damaged, _ := os.ReadFile(path)
			if _, err := alternatives.SelectionAnswer(ctx, control, f.id+"/issue-alternatives/whole", value.String(proof["requirements"]), compared, "a", value.MustDigest(proof)); err == nil {
				t.Fatal("question writer reset malformed collection")
			}
			if err := alternatives.AnswerSelection(ctx, control, value.String(proof["requirements"]), policies.Answer{Question: "unknown", Governing: "unknown", Statement: "Select b", Interpretation: "b"}); err == nil {
				t.Fatal("answer writer reset malformed collection")
			}
			if err := f.last.retainDevelopmentProof(ctx, proof); err == nil {
				t.Fatal("proof writer accepted damage to related answer authority")
			}
			exact, _ := os.ReadFile(path)
			if !bytes.Equal(damaged, exact) {
				t.Fatal("writer changed malformed original question evidence")
			}
			status, err := f.run(&tasks.Continuation{Retry: true})
			if err != nil || status["alternatives_status"] != "unavailable" || !strings.Contains(value.String(status["error"]), "question collection") || issueAlternativesReport(status)["implementation_prerequisite_verified"] == true {
				t.Fatal("damaged questions allowed native refresh or selection", status, err)
			}
			after, _ := storage.Read(path)
			if !value.Equal(after["go_issue_alternatives_questions"], tc.raw) || !value.Equal(after["go_issue_alternatives"], before["go_issue_alternatives"]) {
				t.Fatal("damaged question evidence or settled proof replaced")
			}
			preserveDevelopmentTasks(t, f, before, calls, originals)
		})
	}
}

func TestDevelopmentMalformedPROriginCannotBecomeAbsenceOrBeRebound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newIssueAlternativeFixture(t)
	if _, err := f.run(nil); err != nil {
		t.Fatal(err)
	}
	m := f.manager()
	if _, err := m.LinkDevelopmentPR(ctx, f.id, "https://github.com/o/r/pull/9"); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/9", f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if origin, err := store.DevelopmentOrigin(); err != nil || origin["request"] != f.id {
		t.Fatal("ordinary association failed", origin, err)
	}
	workflowBefore, _ := os.ReadFile(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	calls := 0
	engine := &Engine{Config: config.Loader{Locations: f.loc}, Repository: "github.com/o/r", Worker: workerFunc(func(context.Context, Request) (Outcome, error) { calls++; return Outcome{Complete: true}, nil })}
	runtime := Runtime{Engine: engine, Locations: f.loc, Repository: engine.Repository, PR: "https://github.com/o/r/pull/9", Directory: f.dir, API: f.api()}
	runtime.Bind()
	for _, tc := range damagedDevelopmentValues() {
		t.Run(tc.name, func(t *testing.T) {
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			manifest["go_development_origin"] = tc.raw
			manifest["foreign_owner_progress"] = value.Map{"receipt": "retain"}
			if err = storage.Write(store.Manifest(), manifest); err != nil {
				t.Fatal(err)
			}
			damaged, _ := os.ReadFile(store.Manifest())
			if _, err = store.DevelopmentOrigin(); err == nil {
				t.Fatal("present damaged origin became absence")
			}
			if err = store.BindDevelopment(ctx, f.id, "github.com/o/r"); err == nil {
				t.Fatal("origin writer rebound damaged authority after prior read")
			}
			if _, err = runtime.DevelopmentAlternatives(ctx); err == nil {
				t.Fatal("PR consumer lost damaged origin gate")
			}
			out, err := engine.Execute(ctx, Request{ID: tasks.ID(), Invocation: config.Invocation{Skill: "dk-workflows:dk-pr-iter", Options: value.Map{"routes": value.Map{"own_pr": value.Map{"instructions": "bounded implementation", "role": "implementation"}}}}})
			if err == nil || !strings.Contains(err.Error(), "damaged PR development origin") || out.Complete || calls != 0 {
				t.Fatal("damaged origin did not stop actual routing at origin validation", out.State, err, calls)
			}
			exact, _ := os.ReadFile(store.Manifest())
			if !bytes.Equal(damaged, exact) {
				t.Fatal("origin read/write/route changed damaged evidence or foreign progress")
			}
			workflowAfter, _ := os.ReadFile(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
			if !bytes.Equal(workflowBefore, workflowAfter) {
				t.Fatal("damaged PR origin reset original workflow/budget")
			}
		})
	}
}

func TestDevelopmentGenuineAbsenceAllowsInitialAuthorityAndRestart(t *testing.T) {
	t.Parallel()
	if state, proof, err := developmentState(value.Map{}); err != nil || state != nil || proof != nil {
		t.Fatal("genuine initial absence rejected", state, proof, err)
	}
	f := newIssueAlternativeFixture(t)
	status, err := f.run(nil)
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true {
		t.Fatal(status, err)
	}
	calls := value.Clone(f.calls)
	before, _ := os.ReadFile(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	status, err = f.run(&tasks.Continuation{})
	if err != nil || issueAlternativesReport(status)["implementation_prerequisite_verified"] != true || !value.Equal(calls, value.Clone(f.calls)) {
		t.Fatal("ordinary valid authority did not reuse", status, err)
	}
	after, _ := os.ReadFile(filepath.Join(f.last.Engine.Lifecycle.Root, "control.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("ordinary restart rewrote valid control")
	}
	store, err := tasks.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "https://github.com/o/r/pull/11", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if origin, err := store.DevelopmentOrigin(); err != nil || origin != nil {
		t.Fatal("genuine origin absence rejected", origin, err)
	}
	if err = store.BindDevelopment(context.Background(), f.id, "github.com/o/r"); err != nil {
		t.Fatal(err)
	}
	valid, _ := os.ReadFile(store.Manifest())
	if err = store.BindDevelopment(context.Background(), f.id, "github.com/o/r"); err != nil {
		t.Fatal(err)
	}
	repeated, _ := os.ReadFile(store.Manifest())
	if !bytes.Equal(valid, repeated) {
		t.Fatal("ordinary idempotent binding changed evidence")
	}
}

func TestDevelopmentPresentNullStateCannotBypassEngineGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	id := tasks.ID()
	control, err := tasks.CreateWorkflow(ctx, loc, id, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = control.PolicyControl(ctx, func(m value.Map) error { m["go_issue_alternatives"] = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	calls := 0
	engine := &Engine{Config: config.Loader{Locations: loc}, Lifecycle: control, Worker: workerFunc(func(context.Context, Request) (Outcome, error) { calls++; return Outcome{Complete: true}, nil })}
	out, err := engine.Execute(ctx, Request{ID: id, Invocation: config.Invocation{Skill: "test:implementation", Instructions: "bounded implementation"}, Role: "implementation"})
	if err == nil || out.Complete || calls != 0 || !strings.Contains(err.Error(), "issue-alternatives gate") {
		t.Fatal("present null authority bypassed Go gate", out.State, err, calls)
	}
	state, err := storage.Read(filepath.Join(control.Root, "control.json"))
	raw, present := state["go_issue_alternatives"]
	if err != nil || !present || raw != nil {
		t.Fatal("engine gate normalized damaged null state", err, state)
	}
}

func TestDevelopmentDamagedQuestionsProjectCurrentAuthorityAcrossOwnerRelease(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f, _, before := settledDevelopmentStateFixture(t)
	calls := value.Clone(f.calls)
	originals := developmentOriginalBytes(t, f, before)
	control := f.last.Engine.Lifecycle
	if err := control.PolicyControl(ctx, func(m value.Map) error {
		m["go_issue_alternatives_questions"] = nil
		m["foreign_owner_progress"] = value.Map{"version": 1, "receipt": "unrelated immutable evidence"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	f.beforeDevelop = func(*Runtime) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	m := f.manager()
	defer closeIssueAlternativeManager(t, m)
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	resumed, err := m.Resume(ctx, f.id, tasks.Continuation{Retry: true})
	if err != nil || resumed["alternatives_status"] != "unavailable" || issueAlternativesReport(resumed)["implementation_prerequisite_verified"] == true {
		t.Fatal("resume exposed unavailable prior authority", err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	active, err := m.StatusContext(ctx, f.id)
	if err != nil || active["state"] != "running" || active["alternatives_status"] != "unavailable" || issueAlternativesReport(active)["implementation_prerequisite_verified"] == true {
		t.Fatal("active status exposed settled authority", err)
	}
	if value.Obj(value.Obj(active["retained_result"])["report"])["implementation_prerequisite_verified"] != true {
		t.Fatal("historical original was not available separately")
	}
	unblock()
	terminal, err := m.Wait(ctx, f.id, 20*time.Second)
	if err != nil || terminal["state"] != "failed" || terminal["alternatives_status"] != "unavailable" || issueAlternativesReport(terminal)["implementation_prerequisite_verified"] == true {
		t.Fatal("released owner restored obsolete authority", terminal["state"], err)
	}
	closeIssueAlternativeManager(t, m)
	reopened := f.manager()
	defer closeIssueAlternativeManager(t, reopened)
	restarted, err := reopened.StatusContext(ctx, f.id)
	if err != nil || restarted["alternatives_status"] != "unavailable" || issueAlternativesReport(restarted)["implementation_prerequisite_verified"] == true {
		t.Fatal("restart adopted prior authority", err)
	}
	preserveDevelopmentTasks(t, f, before, calls, originals)
}
