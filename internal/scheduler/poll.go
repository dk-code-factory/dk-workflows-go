package scheduler

import (
	"context"
	"errors"
	"time"
)

const pollSchema = `
ALTER TABLE repositories ADD COLUMN cursor INTEGER NOT NULL DEFAULT 0;
ALTER TABLE repositories ADD COLUMN reconciled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE repositories ADD COLUMN due INTEGER NOT NULL DEFAULT 0;
ALTER TABLE repositories ADD COLUMN failures INTEGER NOT NULL DEFAULT 0;
ALTER TABLE settings ADD COLUMN limited INTEGER NOT NULL DEFAULT 0;
CREATE TABLE observations(
 repo TEXT NOT NULL REFERENCES repositories(repo),
 number INTEGER NOT NULL, pull INTEGER NOT NULL, updated INTEGER NOT NULL, closed INTEGER NOT NULL,
 PRIMARY KEY(repo,number)
) STRICT;
PRAGMA user_version=5;`

type Poll struct {
	Repository string `json:"repository"`
	Directory  string `json:"-"`
	Pin        string `json:"-"`
	Cursor     int64  `json:"cursor"`
	Reconciled int64  `json:"reconciled"`
	Due        int64  `json:"due"`
	Failures   int    `json:"failures"`
	Limited    int64  `json:"limited_until"`
}

type Observation struct {
	Number  int
	Pull    bool
	Updated int64
	Closed  bool
}

// Polls returns installation-backed registrations only. Rate limits are shared
// across the installation, including repositories enrolled during a cooldown.
func (s *Store) Polls(ctx context.Context) ([]Poll, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT repo,directory,installation,cursor,reconciled,due,failures,limited FROM repositories CROSS JOIN settings WHERE installation<>'' ORDER BY due,repo`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Poll{}
	for rows.Next() {
		var p Poll
		if err := rows.Scan(&p.Repository, &p.Directory, &p.Pin, &p.Cursor, &p.Reconciled, &p.Due, &p.Failures, &p.Limited); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SavePoll publishes the complete scan and its high water mark together.
// Full scans also remove transferred or deleted objects. Never hold a write
// transaction while waiting for GitHub.
func (s *Store) SavePoll(ctx context.Context, p Poll, items []Observation, full bool, due time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if full {
		if _, err = tx.ExecContext(ctx, "DELETE FROM observations WHERE repo=?", p.Repository); err != nil {
			return err
		}
	}
	cursor := p.Cursor
	for _, v := range items {
		if v.Number <= 0 || v.Updated <= 0 {
			return errors.New("invalid observation")
		}
		cursor = max(cursor, v.Updated)
		if _, err = tx.ExecContext(ctx, `INSERT INTO observations VALUES(?,?,?,?,?) ON CONFLICT(repo,number) DO UPDATE SET updated=excluded.updated,closed=excluded.closed,pull=excluded.pull WHERE excluded.updated>=observations.updated`, p.Repository, v.Number, v.Pull, v.Updated, v.Closed); err != nil {
			return err
		}
	}
	reconciled := p.Reconciled
	if full {
		reconciled = s.now().Unix()
	}
	if err = owned(tx.ExecContext(ctx, `UPDATE repositories SET cursor=?,reconciled=?,due=?,failures=0 WHERE repo=? AND installation=? AND cursor=? AND due=?`, cursor, reconciled, due.Unix(), p.Repository, p.Pin, p.Cursor, p.Due)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeferPoll(ctx context.Context, p Poll, due, limit time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = owned(tx.ExecContext(ctx, `UPDATE repositories SET due=?,failures=failures+1 WHERE repo=? AND installation=? AND due=?`, due.Unix(), p.Repository, p.Pin, p.Due)); err != nil {
		return err
	}
	if !limit.IsZero() {
		if _, err = tx.ExecContext(ctx, "UPDATE settings SET limited=max(limited,?)", limit.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Observations(ctx context.Context, repo string, after int) ([]Observation, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT number,pull,updated,closed FROM observations WHERE repo=? AND number>? ORDER BY number LIMIT 100", repo, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Observation
	for rows.Next() {
		var v Observation
		if err = rows.Scan(&v.Number, &v.Pull, &v.Updated, &v.Closed); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
