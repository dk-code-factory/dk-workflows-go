package workflow

import (
	"context"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

// This transient guard carries original authority through one joined iteration.
// The existing control record, not cancellation or live PR state, is authoritative.
// No guard check runs inside a workflow control transaction or holds its lock
// across a native callback, source effect, or sibling join.
type developmentStopKey struct{}
type developmentStopGuard struct {
	control  *tasks.Workflow
	id       string
	original plugin.Input
	cancel   context.CancelCauseFunc
}

func (g *developmentStopGuard) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return context.Cause(ctx)
	}
	if err := plugin.CheckDevelopmentIterationStop(ctx, g.control, g.id, g.original); err != nil {
		g.cancel(err)
		return err
	}
	return nil
}

func (g *developmentStopGuard) observe(ctx context.Context, cause error) error {
	if !plugin.DevelopmentIterationTerminal(cause) {
		return cause
	}
	retained := plugin.DevelopmentIterationStop(ctx, g.control, g.id, g.original, cause)
	// Persistence completes before cancellation. A failed persistence attempt
	// also stops this live iteration; it cannot grant further work authority.
	g.cancel(retained)
	return retained
}

func checkDevelopmentStop(ctx context.Context, requests ...Request) error {
	if guard, ok := ctx.Value(developmentStopKey{}).(*developmentStopGuard); ok {
		if err := guard.check(ctx); err != nil {
			return err
		}
	}
	for _, request := range requests {
		if a := request.development; a != nil {
			if err := plugin.CheckDevelopmentIterationStop(ctx, a.Control, a.ID, a.Original); err != nil {
				return err
			}
		}
	}
	return nil
}

func observeDevelopmentStop(ctx context.Context, cause error) error {
	if guard, ok := ctx.Value(developmentStopKey{}).(*developmentStopGuard); ok {
		return guard.observe(ctx, cause)
	}
	return cause
}
