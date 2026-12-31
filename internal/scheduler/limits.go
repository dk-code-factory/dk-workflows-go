package scheduler

import (
	"context"
	"errors"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

const limitSchema = `
ALTER TABLE settings ADD COLUMN stop TEXT NOT NULL DEFAULT '' CHECK(stop IN ('','maintenance','emergency'));
CREATE TABLE provider_calls(
 id TEXT PRIMARY KEY,job TEXT NOT NULL REFERENCES jobs(id),repo TEXT NOT NULL,provider TEXT NOT NULL,
 day TEXT NOT NULL,started INTEGER NOT NULL,finished INTEGER,
 outcome TEXT NOT NULL CHECK(outcome IN ('running','success','failure','unknown'))
) STRICT;
CREATE INDEX by_day ON provider_calls(day,repo);
CREATE INDEX by_job ON provider_calls(job);
CREATE INDEX by_provider ON provider_calls(provider,outcome);
CREATE TABLE breakers(provider TEXT PRIMARY KEY,failures INTEGER NOT NULL,until_ms INTEGER NOT NULL) STRICT;
PRAGMA user_version=7;`

func (s *Store) Stop(ctx context.Context, mode string) error {
	switch mode {
	case "maintenance", "emergency":
		return owned(s.db.ExecContext(ctx, `UPDATE settings SET mode='draining',stop=? WHERE stop!='emergency' OR ?='emergency'`, mode, mode))
	case "reset-stop":
		return owned(s.db.ExecContext(ctx, `UPDATE settings SET mode='paused',stop='' WHERE stop!='' AND NOT EXISTS(SELECT 1 FROM jobs WHERE state='running')`))
	}
	return errors.New("invalid stop action")
}

type controls struct {
	s *Store
	c Claim
}

func (s *Store) Controls(c Claim) servicepolicy.Controls { return controls{s, c} }

func (a controls) Check(ctx context.Context) error {
	var allowed bool
	if err := a.s.db.QueryRowContext(ctx, `SELECT stop!='emergency' AND EXISTS(SELECT 1 FROM jobs WHERE id=? AND claim=? AND state='running') FROM settings`, a.c.ID, a.c.token).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return errors.New("emergency stop or lost workflow claim")
	}
	return nil
}

var errCapacity = errors.New("provider at capacity")

func (a controls) Begin(ctx context.Context, provider string, l servicepolicy.Limits) (func(bool) error, error) {
	if provider != "claude" && provider != "codex" {
		return nil, errors.New("unsupported service provider")
	}
	for {
		id, err := a.reserve(ctx, provider, l)
		if errors.Is(err, errCapacity) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(250 * time.Millisecond):
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		return func(ok bool) error { return a.finish(provider, id, l, ok) }, nil
	}
}

func (a controls) reserve(ctx context.Context, provider string, l servicepolicy.Limits) (string, error) {
	tx, err := a.s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	now := a.s.now().UTC()
	day := now.Format(time.DateOnly)
	var repo string
	if err = tx.QueryRowContext(ctx, `SELECT repo FROM jobs,settings WHERE id=? AND claim=? AND state='running' AND stop!='emergency'`, a.c.ID, a.c.token).Scan(&repo); err != nil {
		return "", errors.New("provider admission stopped")
	}
	var open, active int64
	if err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT until_ms FROM breakers WHERE provider=?),0),(SELECT count(*) FROM provider_calls WHERE provider=? AND outcome='running')`, provider, provider).Scan(&open, &active); err != nil {
		return "", err
	}
	if open > now.UnixMilli() {
		return "", errors.New("provider circuit open")
	}
	if l.Concurrent > 0 && active >= int64(l.Concurrent) {
		return "", errCapacity
	}
	for _, scope := range []struct {
		limit       *int
		name, query string
		args        []any
	}{
		{l.Daily, "daily", "SELECT count(*) FROM provider_calls WHERE day=?", []any{day}},
		{l.Repository, "repository", "SELECT count(*) FROM provider_calls WHERE day=? AND repo=?", []any{day, repo}},
		{l.Workflow, "workflow", "SELECT count(*) FROM provider_calls WHERE job=?", []any{a.c.ID}},
	} {
		if scope.limit == nil {
			continue
		}
		var used int
		if err = tx.QueryRowContext(ctx, scope.query, scope.args...).Scan(&used); err != nil {
			return "", err
		}
		if used >= *scope.limit {
			return "", errors.New(scope.name + " provider attempt budget exhausted")
		}
	}
	id := tasks.ID()
	if _, err = tx.ExecContext(ctx, `INSERT INTO provider_calls(id,job,repo,provider,day,started,outcome) VALUES(?,?,?,?,?,?,'running')`, id, a.c.ID, repo, provider, day, now.UnixMilli()); err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func (a controls) finish(provider, id string, l servicepolicy.Limits, ok bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx, err := a.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := a.s.now()
	result := "failure"
	if ok {
		result = "success"
	}
	if err = owned(tx.ExecContext(ctx, `UPDATE provider_calls SET outcome=?,finished=? WHERE id=? AND job=? AND outcome='running'`, result, now.UnixMilli(), id, a.c.ID)); err != nil {
		return err
	}
	var failures int
	if err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT failures FROM breakers WHERE provider=?),0)`, provider).Scan(&failures); err != nil {
		return err
	}
	until := int64(0)
	if ok {
		failures = 0
	} else {
		failures++
		if l.Failures > 0 && failures >= l.Failures {
			until = now.Add(time.Duration(l.Cooldown) * time.Second).UnixMilli()
			failures = 0
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO breakers VALUES(?,?,?) ON CONFLICT(provider) DO UPDATE SET failures=excluded.failures,until_ms=max(breakers.until_ms,excluded.until_ms)`, provider, failures, until); err != nil {
		return err
	}
	return tx.Commit()
}
