package scheduler

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

func TestDurableProviderLimits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	q := open(t, loc)
	now := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	q.now = func() time.Time { return now }
	a := claim(t, q, submit(t, q, spec("a")).ID)
	b := claim(t, q, submit(t, q, spec("b")).ID)
	other := spec("c")
	other.Repository = "github.com/o/other"
	c := claim(t, q, submit(t, q, other).ID)
	one, two, three := 1, 2, 3
	limits := servicepolicy.Limits{Workflow: &one, Repository: &two, Daily: &three, Concurrent: 1, Failures: 2, Cooldown: 60}
	begin := func(c Claim, provider string) func(bool) error {
		t.Helper()
		finish, err := q.Controls(c).Begin(ctx, provider, limits)
		if err != nil {
			t.Fatal(err)
		}
		return finish
	}
	deny := func(c Claim, provider, want string) {
		t.Helper()
		if _, err := q.Controls(c).Begin(ctx, provider, limits); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatal(err, want)
		}
	}
	finish := begin(a, "codex")
	wait, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	if _, err := q.Controls(b).Begin(wait, "codex", limits); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := finish(false); err != nil {
		t.Fatal(err)
	}
	if err := finish(true); !errors.Is(err, ErrOwner) {
		t.Fatal(err)
	}
	deny(a, "claude", "workflow")
	if err := begin(b, "codex")(false); err != nil {
		t.Fatal(err)
	}
	deny(b, "claude", "repository")
	deny(c, "codex", "circuit")
	q = open(t, loc)
	q.now = func() time.Time { return now }
	deny(c, "codex", "circuit")
	now = now.Add(time.Minute)
	orphan := begin(c, "codex")
	deny(b, "claude", "daily")
	if err := q.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := orphan(true); !errors.Is(err, ErrOwner) {
		t.Fatal(err)
	}
	a = claim(t, q, a.ID)
	deny(a, "codex", "daily")
	now = now.Add(time.Hour)
	deny(a, "codex", "workflow")
	limits.Workflow = &two
	if err := begin(a, "codex")(true); err != nil {
		t.Fatal(err)
	}
}

func TestStopSurvivesRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	q := open(t, loc)
	a := claim(t, q, submit(t, q, spec("work")).ID)
	if err := q.Stop(ctx, "maintenance"); err != nil {
		t.Fatal(err)
	}
	if err := q.Controls(a).Check(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Submit(ctx, spec("new")); err == nil {
		t.Fatal("admitted during maintenance")
	}
	if err := q.Stop(ctx, "emergency"); err != nil {
		t.Fatal(err)
	}
	q = open(t, loc)
	if q.Controls(a).Check(ctx) == nil || q.Stop(ctx, "reset-stop") == nil || q.Mode(ctx, "active") == nil || q.Stop(ctx, "maintenance") == nil {
		t.Fatal("overrode stop")
	}
	if _, err := q.Controls(a).Begin(ctx, "codex", servicepolicy.Limits{}); err == nil {
		t.Fatal("launched during stop")
	}
	if err := q.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	idle(t, q)
	if err := q.Stop(ctx, "reset-stop"); err != nil {
		t.Fatal(err)
	}
	idle(t, q)
	if err := q.Mode(ctx, "active"); err != nil {
		t.Fatal(err)
	}
	claim(t, q, a.ID)
}
