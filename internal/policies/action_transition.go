package policies

import (
	"context"
	"errors"
	"strings"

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
	r.resourceContext = ctx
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
				// A swap or replacement may also write this endpoint.
			}
			if effect.Path == before.Path {
				expected.Exists = effect.After != ""
				expected.Hash = effect.After
				expected.Mode = effect.AfterMode
				expected.Kind = ""
				expected.Children = nil
				found = true
				break
			}
		}
		if (!found || !value.Equal(expected, now)) && !topologySourceTransition(before, now, a.effects) {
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

func topologySourceTransition(before, now SourceObservation, effects []Change) bool {
	if before.Path != now.Path || before.Physical != now.Physical || !topologyEndpoint(effects, before.Path) {
		return false
	}
	if now.Kind == "directory" {
		if before.Kind != "directory" {
			valid := false
			for _, effect := range effects {
				if effect.removedPath() == before.Path && effect.Before == before.Hash && effect.BeforeMode == before.Mode {
					valid = true
				}
			}
			if !valid {
				return false
			}
		}
		if before.Kind == "directory" {
			if now.Mode != before.Mode {
				return false
			}
		} else if now.Mode != 0755 {
			return false
		}
		old := map[string]bool{}
		for _, child := range before.Children {
			old[child] = true
		}
		current := map[string]bool{}
		for _, child := range now.Children {
			current[child] = true
		}
		for child := range old {
			if current[child] {
				continue
			}
			allowed := false
			for _, effect := range effects {
				removed := effect.removedPath()
				if strings.HasPrefix(removed, before.Path+"/"+child+"/") || removed == before.Path+"/"+child {
					allowed = true
				}
			}
			if !allowed {
				return false
			}
		}
		for child := range current {
			if old[child] {
				continue
			}
			allowed := false
			for _, effect := range effects {
				if effect.After != "" && (effect.Path == before.Path+"/"+child || strings.HasPrefix(effect.Path, before.Path+"/"+child+"/")) {
					allowed = true
				}
			}
			if !allowed {
				return false
			}
		}
		return true
	}
	if !now.Exists && before.Kind == "directory" {
		for _, effect := range effects {
			if effect.After != "" && effect.Path == before.Path {
				return true
			}
		}
	}
	return false
}

func (a *ActionTransition) permitsBlockedDeletion(parent, path, hash string, mode uint32) bool {
	created, deleted := false, false
	for _, effect := range a.effects {
		if effect.Path == parent && (effect.Kind == "rename" || effect.Before == "") && effect.After == hash && effect.AfterMode == mode {
			created = true
		}
		if effect.removedPath() == path {
			deleted = true
		}
	}
	if !created || !deleted {
		return false
	}
	for _, sources := range a.original {
		if sources == nil {
			continue
		}
		directory, leaf := false, false
		for _, entry := range sources.Entries {
			directory = directory || entry.Path == parent && entry.Kind == "directory"
			leaf = leaf || entry.Path == path && entry.Exists && entry.Kind == ""
		}
		if directory && leaf {
			return true
		}
	}
	return false
}
