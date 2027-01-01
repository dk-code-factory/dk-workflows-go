package workflow

import (
	"context"
	"maps"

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
