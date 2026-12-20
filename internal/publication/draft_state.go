package publication

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const MarkReady = "mark-ready"
const ConvertToDraft = "convert-to-draft"

// DraftPublisher is a controller-only adapter. Guard consumes the original
// workflow authority and current obligations. Effect observation stays available
// after a race that invalidates those obligations.
type DraftPublisher struct {
	API            github.API
	Repository, PR string
	Guard          func(context.Context, value.Map, github.LifecyclePin, bool) error
}

func DraftExpected(pin github.LifecyclePin, state github.DraftState) value.Map {
	p := pin.Pull
	return value.Map{"head": p.Head, "base": p.Base, "target": p.BaseTip, "head_ref": p.HeadRef, "head_repository": p.HeadRepository, "base_ref": p.BaseRef, "draft": p.Draft, "node": state.Node, "actor": state.Viewer, "event": state.Latest().ID}
}

func (p DraftPublisher) request(operation value.Map) (value.Map, bool, error) {
	req := value.Obj(operation["request"])
	e := value.Obj(req["expected"])
	actualDraft, known := e["draft"].(bool)
	kind := req["kind"]
	if (kind != MarkReady && kind != ConvertToDraft) || !strings.EqualFold(value.String(req["target"]), p.PR) || !known ||
		actualDraft != (kind == MarkReady) || !value.Text(e["node"]) || value.Int(e["actor"]) < 1 || len(e) != 10 || !value.Text(operation["operation_id"]) {
		return nil, false, errors.New("draft transition has invalid journal identity")
	}
	return e, !actualDraft, nil
}

func (p DraftPublisher) observe(ctx context.Context, operation value.Map) (github.LifecyclePin, github.DraftState, error) {
	pin, err := github.ObserveLifecycle(ctx, p.API, p.Repository, p.PR)
	if err != nil {
		return pin, github.DraftState{}, err
	}
	state, err := github.ObserveDraftState(ctx, p.API, pin.Pull)
	if err == nil {
		e := value.Obj(value.Obj(operation["request"])["expected"])
		if state.Node != e["node"] || !value.Equal(state.Viewer, e["actor"]) || pin.Pull.HeadRef != e["head_ref"] ||
			pin.Pull.HeadRepository != e["head_repository"] || pin.Pull.BaseRef != e["base_ref"] {
			err = errors.New("draft transition subject or actor changed")
		}
	}
	return pin, state, err
}

func (p DraftPublisher) Check(ctx context.Context, operation value.Map, after bool) error {
	expected, desired, err := p.request(operation)
	if err != nil {
		return err
	}
	pin, state, err := p.observe(ctx, operation)
	if err != nil {
		return err
	}
	current := DraftExpected(pin, state)
	if after {
		event := value.Obj(operation["receipt"])["event"]
		expected = value.Merge(expected, value.Map{"event": event, "draft": desired})
	}
	if !value.Equal(current, expected) {
		return errors.New("draft transition head, target, state, or timeline changed")
	}
	if err = github.RequireWriteAccess(ctx, p.API, pin.Pull); err != nil {
		return err
	}
	if p.Guard == nil {
		return errors.New("draft transition requires its workflow controller")
	}
	return p.Guard(ctx, operation, pin, after)
}

func (p DraftPublisher) Send(ctx context.Context, operation value.Map) (any, error) {
	if err := p.Check(ctx, operation, false); err != nil {
		return nil, &notDispatchedError{err}
	}
	expected, desired, err := p.request(operation)
	if err != nil {
		return nil, &notDispatchedError{err}
	}
	return github.ChangeDraftState(ctx, p.API, value.String(expected["node"]), value.String(operation["operation_id"]), desired)
}

func (p DraftPublisher) Observe(ctx context.Context, operation value.Map) (any, error) {
	expected, desired, err := p.request(operation)
	if err != nil {
		return nil, err
	}
	pin, state, err := p.observe(ctx, operation)
	if err != nil {
		return nil, err
	}
	if pin.Pull.Draft != desired {
		return nil, errors.New("draft transition effect is not observed")
	}
	event, err := state.TransitionAfter(value.String(expected["event"]), value.Int(expected["actor"]), desired)
	if err != nil {
		return nil, err
	}
	return value.Map{"event": event.ID, "node": state.Node, "draft": desired, "head": pin.Pull.Head, "base": pin.Pull.Base, "target": pin.Pull.BaseTip,
		"residual_race": "GitHub does not condition the transition on head or base, and same-actor concurrent actions cannot be distinguished after a lost response"}, nil
}
