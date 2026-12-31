package servicepolicy

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Attempt limits include unsuccessful and unresolved invocations. An omitted
// budget leaves its scope unbounded. Explicit zero denies new attempts.
type Limits struct {
	Daily, Repository, Workflow    *int
	Concurrent, Failures, Cooldown int
}

func (l *Limits) parse(m value.Map, global bool) error {
	if len(m) == 0 {
		return errors.New("empty service limits")
	}
	for k, v := range m {
		num, ok := v.(json.Number)
		n, err := strconv.Atoi(string(num))
		if !ok || err != nil || n < 0 || n > 1000000000 {
			return errors.New("invalid service limit")
		}
		switch {
		case global && k == "daily_attempts":
			l.Daily = &n
		case !global && k == "daily_attempts":
			l.Repository = &n
		case !global && k == "workflow_attempts":
			l.Workflow = &n
		case global && k == "provider_concurrency" && n > 0 && n <= 64:
			l.Concurrent = n
		case global && k == "consecutive_failures" && n > 0:
			l.Failures = n
		case global && k == "cooldown_seconds" && n > 0 && n <= 86400:
			l.Cooldown = n
		default:
			return errors.New("invalid service limit " + k)
		}
	}
	if global && (l.Failures > 0) != (l.Cooldown > 0) {
		return errors.New("circuit breaker requires both failure count and cooldown")
	}
	return nil
}

type Controls interface {
	Check(context.Context) error
	Begin(context.Context, string, Limits) (func(bool) error, error)
}

func (g Gate) WithControls(c Controls) Gate { g.controls = c; return g }

func BeginProvider(ctx context.Context, provider string) (func(bool) error, error) {
	g, bound := Bound(ctx)
	if !bound {
		return func(bool) error { return nil }, nil
	}
	if g.controls == nil {
		return nil, errors.New("service provider accounting unavailable")
	}
	p, err := g.Current()
	if err != nil {
		return nil, err
	}
	var limits Limits
	if p.Limits != nil {
		limits = *p.Limits
	}
	finish, err := g.controls.Begin(ctx, provider, limits)
	if err != nil {
		return nil, err
	}
	if _, err = g.Current(); err != nil {
		return nil, errors.Join(err, finish(false))
	}
	if err = BeforeEffect(ctx); err != nil {
		return nil, errors.Join(err, finish(false))
	}
	return finish, nil
}
