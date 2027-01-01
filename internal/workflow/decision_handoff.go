package workflow

import (
	"context"
	"maps"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const decisionHandoffField = "pr_decision_handoff"

type decisionHandoffKey struct{}
type decisionHandoff struct {
	assignment string
	evidence   value.Map
}

// A typed marker distinguishes live Decisions controller output from arbitrary
// report extensions. A group can affect later groups, never its parallel peers.
func advanceDecisions(ctx context.Context, outcomes []Outcome) context.Context {
	state, ok := ctx.Value(decisionHandoffKey{}).(decisionHandoff)
	if !ok {
		return ctx
	}
	for _, out := range outcomes {
		if out.reconciledDecisions != nil && outcomeSatisfied(out) && !out.Historical {
			state.evidence = out.reconciledDecisions
			ctx = context.WithValue(ctx, decisionHandoffKey{}, state)
		}
	}
	return ctx
}

func bindDecisionHandoff(ctx context.Context, req Request) Request {
	// Erase before binding. Recursive map merging must not retain a caller's
	// additional claims alongside authenticated fields.
	if _, exists := req.Inputs[decisionHandoffField]; exists {
		req.Inputs = maps.Clone(req.Inputs)
		delete(req.Inputs, decisionHandoffField)
	}
	state, ok := ctx.Value(decisionHandoffKey{}).(decisionHandoff)
	if !ok || state.evidence == nil {
		return req
	}
	return req.withControllerEvidence(decisionHandoffField, state.evidence)
}

func decisionInstructions(ctx context.Context, req Request) string {
	state, _ := ctx.Value(decisionHandoffKey{}).(decisionHandoff)
	if state.assignment == "" || state.assignment == req.Invocation.Instructions {
		return req.Invocation.Instructions
	}
	if req.Invocation.Instructions == "" {
		return state.assignment
	}
	return state.assignment + "\n\nAdditional Decisions instructions\n" + req.Invocation.Instructions
}

// This assessment belongs to the fixing coordinator. It does not insert a
// configured skill, restore a removed finalizer, or carry publication inputs.
func (r *Runtime) coordinateDecisions(ctx context.Context, parent Request, comparison *Outcome) (Outcome, error) {
	if r.PR == "" {
		return Outcome{}, nil
	}
	phase := "requirements"
	inputs := value.Map{}
	if parent.hasControllerEvidence("development_alternatives") {
		inputs["development_alternatives"] = parent.Inputs["development_alternatives"]
	}
	if comparison != nil {
		phase = "selection"
		inputs["comparison"] = dependencyOutcomes([]Outcome{*comparison})
	}
	req := Request{ID: parent.ID + "/decisions-" + phase, Invocation: config.Invocation{Skill: prDecisionSkill, Agent: parent.Invocation.Agent, Instructions: parent.Invocation.Instructions}, Inputs: inputs, policyRoot: parent.policyRoot, policyOrigins: parent.policyOrigins, Validation: parent.Validation, ValidationProfile: parent.ValidationProfile, DecisionPolicies: parent.DecisionPolicies}
	paths := []string{}
	req.Binding = &StageBinding{Paths: &paths}
	if selected := sourcePaths(parent); selected != nil {
		req.Binding.Paths = selected
	}
	out, err := r.reconcilePR(ctx, req)
	if err != nil {
		return out, err
	}
	// Native receipts and the complete PR snapshot belong to the assessment.
	// A new head alone must not invalidate a completed edit or scoped reviewer.
	// Bind the original task, assignment and exact sourced commitments instead.
	proof := out.reconciledDecisions
	out.reconciledDecisions = value.Map{"task": proof["task"], "original_instructions": proof["original_instructions"], "decisions": proof["decisions"]}
	return out, nil
}

// A CI observation, independent verification or routing-only plan does not
// consume design choices. Preserve its original admission and recovery path.
func needsFixConstraints(parent Request, prefix, groups [][]config.Invocation) bool {
	if len(prefix) > 0 {
		return true
	}
	for _, group := range groups {
		for _, call := range group {
			if call.Skill == "dk-workflows:dk-pr-feedback-address" {
				if parent.Inputs["action"] == nil {
					return true
				}
				continue
			}
			role := call.Role
			if role == "" {
				role = config.DefaultRole(call.Skill)
			}
			if role == "implementation" || role == "coding" {
				return true
			}
		}
	}
	return false
}
