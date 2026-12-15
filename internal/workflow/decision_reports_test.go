package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestManagedDecisionAnswerOriginalConsumedBeforeEffectAndReadiness(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	f.effects = []fileEffect{allImplementationEffects()[1]}
	profile := policyFixture(t, f.loc, "github.com/o/r", "modify.go", false)
	control := repairControl(t, f.loc, tasks.ID(), profile)
	if err := control.Admit(context.Background(), "managed-report-fixture"); err != nil {
		t.Fatal(err)
	}
	f.runtime.Engine = &Engine{Config: f.sdk.Config, Lifecycle: control, PolicyDirectory: f.directory, Repository: "github.com/o/r"}
	f.request.DecisionPolicies = profile
	f.beforeEffect = func(ctx context.Context, native agents.Request, tool agents.Tool, effect fileEffect) error {
		raw, _ := json.Marshal(effect)
		if _, err := tool.Execute(ctx, raw); err == nil {
			return errors.New("silence authorized managed edit")
		}
		state, err := policies.Read(ctx, control)
		if err != nil || len(state.Reports()) != 1 {
			return errors.New("managed edit did not retain private report")
		}
		reports := state.Reports()
		// A fresh control sees the same question and exact scope without native
		// task/attempt admission. The proposed action remains blocked.
		if _, err = tool.Execute(ctx, raw); err == nil {
			return errors.New("polling authorized managed edit")
		}
		state, err = policies.Read(ctx, &tasks.Workflow{Root: control.Root})
		if err != nil || !value.Equal(state.Reports(), reports) {
			return errors.New("managed gate duplicated question across observation")
		}
		q := reports[0]
		if err = policies.AnswerQuestion(ctx, control, f.runtime.policyResolver(), policies.Answer{Question: q.Question, Governing: q.Governing, Statement: "I permit this exact managed edit", Interpretation: "permit this exact managed edit", Permit: true}); err != nil {
			return err
		}
		path := filepath.Join(control.Root, "decision-answers", q.Question+".json")
		original, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err = os.WriteFile(path, []byte("damaged original user evidence"), 0600); err != nil {
			return err
		}
		if _, err = tool.Execute(ctx, raw); err == nil {
			return errors.New("managed effect ignored damaged original user answer")
		}
		rows, err := f.store.SourceEdits("")
		if err != nil || len(rows) != 0 {
			return errors.New("denied managed edit created an effect/attempt")
		}
		// The source is explicitly restored by this offline corruption fixture,
		// not by controller repair/reconstruction of an absent original.
		return os.WriteFile(path, original, 0600)
	}
	if out, err := f.execute(); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	rows, err := f.store.SourceEdits("")
	if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
		t.Fatal("missing exactly one managed effect", rows, err)
	}
	// Applying source permission cannot silently authorize later readiness. The
	// shared production controller boundary retains a separate exact question.
	action := policies.Action{Boundary: "ready", Evidence: value.Hash([]byte("current readiness evidence")), Changes: []policies.Change{{Path: "modify.go", Kind: "modify", Before: value.Hash([]byte("before\n")), After: value.Hash([]byte("after\n")), BeforeMode: 0644, AfterMode: 0644}}}
	if err := f.runtime.CheckDecisionAction(context.Background(), f.request, action); err == nil {
		t.Fatal("apply permit authorized readiness")
	}
	state, err := policies.Read(context.Background(), control)
	if err != nil || len(state.Reports()) != 2 {
		t.Fatal(state, err)
	}
	for _, report := range state.Reports() {
		if report.Scope.Boundary != "ready" {
			continue
		}
		if err = policies.AnswerQuestion(context.Background(), control, f.runtime.policyResolver(), policies.Answer{Question: report.Question, Governing: report.Governing, Statement: "I permit this exact readiness boundary", Interpretation: "permit this exact readiness boundary", Permit: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err = f.runtime.CheckDecisionAction(context.Background(), f.request, action); err != nil {
		t.Fatal("readiness boundary did not consume exact current answer", err)
	}
	// A renewed current readiness evidence cannot consume the historical answer.
	action.Evidence = value.Hash([]byte("different current readiness evidence"))
	if err = f.runtime.CheckDecisionAction(context.Background(), f.request, action); err == nil {
		t.Fatal("stale readiness answer released changed evidence")
	}
}

func TestDecisionAnswerOriginalRequiredAtActualPublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, request := dismissalWorkflow(t)
	request.Inputs["action"] = "suggestion-dismiss"
	profile := policyFixture(t, r.Locations, r.Repository, "tests/integration/_schema.py", false)
	request.ID, request.DecisionPolicies = tasks.ID(), profile
	r.Engine.Lifecycle = repairControl(t, r.Locations, request.ID, profile)
	if out, err := r.Engine.Execute(ctx, request); err == nil || out.Complete || r.Web.(*workflowFinding).writes != 0 {
		t.Fatal(out, err)
	}
	if count := permitActionQuestions(t, r); count != 1 {
		t.Fatal(count)
	}
	state, err := policies.Read(ctx, r.Engine.Lifecycle)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range state.Questions {
		if err = os.Remove(filepath.Join(r.Engine.Lifecycle.Root, "decision-answers", q.ID+".json")); err != nil {
			t.Fatal(err)
		}
	}
	if err = r.Engine.Lifecycle.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	continued := tasks.WithContinuation(ctx, tasks.Continuation{Retry: true})
	if out, err := r.Engine.Execute(continued, request); err == nil || out.Complete || r.Web.(*workflowFinding).writes != 0 {
		t.Fatal("publication accepted a shape-valid permit without its original", out, err)
	}
}
