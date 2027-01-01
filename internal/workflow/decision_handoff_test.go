package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSelectedDecisionHandoff(t *testing.T) {
	t.Parallel()
	const original = "Keep the interface, except the legacy adapter."
	e := &Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Repository: "github.com/o/r", Handlers: map[string]Handler{}}
	evidence := value.Map{"task": "fix/0", "original_instructions": original, "decisions": []any{value.Map{"scope": "legacy adapter", "disposition": "excluded"}}}
	e.Handlers[prDecisionSkill] = func(ctx context.Context, r Request) (Outcome, error) {
		if decisionInstructions(ctx, r) != original {
			return Outcome{}, fmt.Errorf("missing original instructions")
		}
		out := complete(r, value.Map{"pr_decisions": evidence["decisions"]})
		out.reconciledDecisions = evidence
		return out, nil
	}
	var calls []string
	e.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
		if !r.hasControllerEvidence(decisionHandoffField) || !value.Equal(r.Inputs[decisionHandoffField], evidence) {
			return Outcome{}, fmt.Errorf("missing or contaminated handoff on %s: %v", r.ID, r.Inputs)
		}
		calls = append(calls, r.ID)
		return complete(r, value.Map{}), nil
	})
	task := value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}
	req := Request{ID: "fix", Invocation: config.Invocation{Skill: fixOwner, Instructions: original, Options: value.Map{"simplification": value.Map{"enabled": false}, "alternatives": value.Map{"enabled": false}, "tasks": []any{value.Map{"skill": prDecisionSkill}, task}, "finalizers": []any{task}}}, Inputs: value.Map{decisionHandoffField: value.Map{"forged": true}, "task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"1": value.Map{"inputs": []any{}}}}}
	out, err := e.Execute(t.Context(), req)
	if err != nil || !out.Complete || len(calls) != 2 {
		t.Fatal(err, calls, out)
	}
	e.Handlers[prDecisionSkill] = func(ctx context.Context, r Request) (Outcome, error) {
		return Outcome{ID: r.ID, State: "blocked", Report: value.Map{"open_questions": []any{"Which adapter?"}}}, errDecisionQuestions
	}
	req.Inputs = nil
	req.Invocation.Options["tasks"] = []any{value.Map{"skill": prDecisionSkill, "required": false}, task}
	out, err = e.Execute(t.Context(), req)
	if err == nil || out.Complete || len(calls) != 2 || !strings.Contains(err.Error(), errDecisionQuestions.Error()) {
		t.Fatal(err, calls, out)
	}
}

func TestDecisionHandoffIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(t.Context(), decisionHandoffKey{}, decisionHandoff{assignment: "Parent"})
	parent := Request{ID: "fix", Invocation: config.Invocation{Instructions: "Task"}, Inputs: value.Map{decisionHandoffField: value.Map{"forged": true}}}
	if decisionInstructions(ctx, parent) != "Parent\n\nAdditional Decisions instructions\nTask" {
		t.Fatal("assignment lost")
	}
	proof := value.Map{"task": "real"}
	for _, out := range []Outcome{{Complete: true, Report: value.Map{decisionHandoffField: proof}}, {Historical: true, Complete: true, reconciledDecisions: proof}, {State: "blocked", reconciledDecisions: proof}} {
		if bindDecisionHandoff(advanceDecisions(ctx, []Outcome{out}), parent).Inputs[decisionHandoffField] != nil {
			t.Fatal("accepted untrusted result")
		}
	}
	next := advanceDecisions(ctx, []Outcome{{Complete: true, reconciledDecisions: proof}})
	for _, role := range []string{"feedback-assessor", "finalizer-verifier", "reviewer"} {
		child := ciChild(parent, "child", role, "Check the evidence.", value.Map{})
		empty := []string{}
		child.Binding = &StageBinding{Inputs: &empty}
		engine := Engine{}
		prepared, err := engine.prepareLeaf(next, child)
		if err == nil {
			prepared, err = bindStageInputs(prepared)
		}
		if err != nil || !value.Equal(prepared.Inputs[decisionHandoffField], proof) {
			t.Fatal(role, err, prepared.Inputs)
		}
	}
	if bindDecisionHandoff(ctx, parent).Inputs[decisionHandoffField] != nil || value.Obj(parent.Inputs[decisionHandoffField])["forged"] != true {
		t.Fatal("mutated sibling or parent")
	}
}

func TestCoordinatorDecisionOrder(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"requirements", "selection", "none"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			e := &Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Repository: "github.com/o/r", Handlers: map[string]Handler{}}
			var order []string
			e.fixDecisions = func(ctx context.Context, req Request, comparison *Outcome) (Outcome, error) {
				phase := "requirements"
				if comparison != nil {
					phase = "selection"
					if comparison.Report["choice"] != "A" {
						return Outcome{}, fmt.Errorf("missing choice")
					}
				}
				order = append(order, phase)
				if stop == phase {
					return Outcome{State: "blocked"}, errDecisionQuestions
				}
				return Outcome{Complete: true, reconciledDecisions: value.Map{"phase": phase}}, nil
			}
			e.Handlers[issueProvider] = func(ctx context.Context, r Request) (Outcome, error) {
				if value.Obj(bindDecisionHandoff(ctx, r).Inputs[decisionHandoffField])["phase"] != "requirements" {
					return Outcome{}, fmt.Errorf("missing requirements")
				}
				order = append(order, "comparison")
				return complete(r, value.Map{"choice": "A"}), nil
			}
			e.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
				if value.Obj(r.Inputs[decisionHandoffField])["phase"] != "selection" {
					return Outcome{}, fmt.Errorf("missing reconciled choice")
				}
				order = append(order, r.ID)
				return complete(r, value.Map{}), nil
			})
			req := Request{ID: "fix", Invocation: config.Invocation{Skill: fixOwner, Options: value.Map{"tasks": []any{value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}}, "simplification": value.Map{"enabled": false}, "finalizers": []any{}}}}
			out, err := e.Execute(t.Context(), req)
			want := map[string]string{"requirements": "requirements", "selection": "requirements,comparison,selection", "none": "requirements,comparison,selection,fix/1"}[stop]
			if strings.Join(order, ",") != want || (err == nil) != (stop == "none") || out.Complete != (stop == "none") {
				t.Fatal(order, err, out)
			}
		})
	}
}
