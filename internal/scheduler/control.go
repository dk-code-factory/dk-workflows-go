package scheduler

import (
	"context"
	"errors"
)

type Status struct {
	Stop        string `json:"stop,omitempty"`
	Mode        string `json:"mode"`
	Capacity    int    `json:"capacity"`
	Running     int    `json:"running"`
	Queued      int    `json:"queued"`
	Interrupted int    `json:"interrupted"`
	Drained     bool   `json:"drained"`
}

func (s *Store) Status(ctx context.Context) (Status, error) {
	var v Status
	err := s.db.QueryRowContext(ctx, `SELECT stop,mode,capacity,
 (SELECT count(*) FROM jobs WHERE state='running'),
 (SELECT count(*) FROM jobs WHERE state='queued'),
 (SELECT count(*) FROM jobs WHERE state='interrupted')
 FROM settings WHERE singleton=1`).Scan(&v.Stop, &v.Mode, &v.Capacity, &v.Running, &v.Queued, &v.Interrupted)
	v.Drained = v.Mode == "draining" && v.Running == 0
	return v, err
}
func (s *Store) Mode(ctx context.Context, mode string) error {
	switch mode {
	case "active", "paused", "draining":
	default:
		return errors.New("unknown dispatch mode")
	}
	return owned(s.db.ExecContext(ctx, "UPDATE settings SET mode=? WHERE singleton=1 AND stop=''", mode))
}
func (s *Store) Register(ctx context.Context, repo, dir string) error {
	if !canonical(repo) || dir == "" {
		return errors.New("invalid registration")
	}
	return owned(s.db.ExecContext(ctx, `INSERT INTO repositories(repo,directory) VALUES(?,?)
 ON CONFLICT(repo) DO UPDATE SET directory=excluded.directory WHERE directory=excluded.directory`, repo, dir))
}
func (s *Store) Checkout(ctx context.Context, repo string) (string, error) {
	var dir string
	err := s.db.QueryRowContext(ctx, "SELECT directory FROM repositories WHERE repo=?", repo).Scan(&dir)
	return dir, err
}

func (s *Store) PinInstallation(ctx context.Context, repo, dir, pin string) error {
	if !digest.MatchString(pin) || !canonical(repo) || dir == "" {
		return errors.New("invalid installation pin")
	}
	return owned(s.db.ExecContext(ctx, `INSERT INTO repositories(repo,directory,installation) VALUES(?,?,?)
 ON CONFLICT(repo) DO UPDATE SET installation=excluded.installation
 WHERE directory=excluded.directory AND (installation='' OR installation=excluded.installation)`, repo, dir, pin))
}
func (s *Store) Installation(ctx context.Context, repo string) (string, error) {
	var pin string
	err := s.db.QueryRowContext(ctx, "SELECT installation FROM repositories WHERE repo=?", repo).Scan(&pin)
	return pin, err
}
