package policies

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ActionTransition is a transient Go controller capability for one exact
// multi-effect transaction. Original permits remain bound to original observed
// sources while each endpoint moves only to its already permitted postimage.
// It is never serialized or accepted from worker/tool/request inputs. Recovery
// cannot recreate it from observed dirty bytes.
type ActionTransition struct {
	control  *tasks.Workflow
	profile  *Profile
	resolver Resolver
	context  Context
	action   Action
	original map[string]*SourceObservations
	effects  []Change
}

func PrepareActionTransition(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context, a Action) (*ActionTransition, error) {
	return PrepareActionTransitionWithEffects(ctx, w, p, r, c, a, a.Changes)
}

// PrepareActionTransitionWithEffects retains a separately derived physical
// transition when the authorized action describes index/committed content.
func PrepareActionTransitionWithEffects(ctx context.Context, w *tasks.Workflow, p *Profile, r Resolver, c Context, a Action, effects []Change) (*ActionTransition, error) {
	if err := (Action{Boundary: "apply", Changes: effects, Evidence: a.Evidence}).Validate(); err != nil {
		return nil, err
	}
	if err := CheckAction(ctx, w, p, r, c, a); err != nil {
		return nil, err
	}
	token := &ActionTransition{control: w, profile: p, resolver: r, context: c, action: a, original: map[string]*SourceObservations{}, effects: effects}
	if p == nil {
		return token, nil
	}
	current := actionContext(c, a)
	for _, binding := range p.Bindings {
		relevant, err := actionRelevant(r, binding, current)
		if err != nil {
			return nil, err
		}
		if !relevant {
			continue
		}
		scope, err := r.scopedResourceContext(binding, current)
		if err != nil {
			return nil, err
		}
		token.original[binding.Policy.ID] = scope.ObservedSources
	}
	return token, nil
}
func (a *ActionTransition) Consume(ctx context.Context) error {
	if a == nil || a.original == nil {
		return errors.New("missing exact action transition authority")
	}
	resolver := a.resolver
	resolver.actionTransition = a
	return CheckAction(ctx, a.control, a.profile, resolver, a.context, a.action)
}
func (a *ActionTransition) observed(binding Binding, current *SourceObservations) (*SourceObservations, error) {
	original, exists := a.original[binding.Policy.ID]
	if !exists {
		return nil, errors.New("action policy relevance changed during transaction")
	}
	if original == nil || current == nil {
		if !value.Equal(original, current) {
			return nil, errors.New("action source knowledge changed during transaction")
		}
		return original, nil
	}
	if len(original.Entries) != len(current.Entries) {
		return nil, errors.New("action source scope changed during transaction")
	}
	for i, before := range original.Entries {
		now := current.Entries[i]
		if value.Equal(before, now) {
			continue
		}
		expected := before
		found := false
		for _, effect := range a.effects {
			if effect.PreviousPath == before.Path && effect.Kind == "rename" {
				expected.Exists = false
				expected.Hash = ""
				expected.Mode = 0
				found = true
				break
			}
			if effect.Path == before.Path {
				expected.Exists = effect.After != ""
				expected.Hash = effect.After
				expected.Mode = effect.AfterMode
				found = true
				break
			}
		}
		if !found || !value.Equal(expected, now) {
			return nil, errors.New("source differs from exact authorized transaction preimage/postimage")
		}
	}
	return original, nil
}

// ActionAssessmentPolicies uses the same conservative path/kind association as
// consumption. Controllers may request independent applicability work only for
// these policies; deterministic matches and permissions remain in CheckAction.
func ActionAssessmentPolicies(p *Profile, r Resolver, c Context, a Action) ([]string, error) {
	if err := a.Validate(); err != nil {
		return nil, err
	}
	selected := []string{}
	if p == nil {
		return selected, nil
	}
	c = actionContext(c, a)
	for _, b := range p.Bindings {
		relevant, err := actionRelevant(r, b, c)
		if err != nil {
			return nil, err
		}
		if !relevant || b.Policy.StopWorkflow {
			continue
		}
		needed, err := actionNeedsSemantic(r, b, c)
		if err != nil {
			return nil, err
		}
		if needed {
			selected = append(selected, b.Policy.ID)
		}
	}
	return selected, nil
}
