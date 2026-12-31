package scheduler

import (
	"context"
	"errors"
)

// Recover is called once under the exclusive daemon lock. No timer can steal a
// live claim. Recovering rows keep their resource reservations while paused.
func (s *Store) Recover(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET
 state=CASE WHEN phase='legacy' THEN 'interrupted' ELSE 'queued' END,
 claim=NULL,recovering=1,updated=? WHERE state IN ('running','interrupted')`, s.now().UnixMilli())
	return err
}

// Reserve fixes the plugin ID before any plugin files can be created. Bind
// then confirms durable admission before the first runner invocation.
func (s *Store) Reserve(ctx context.Context, c Claim) (string, error) {
	if c.Workflow != "" {
		if !identifier.MatchString(c.Workflow) {
			return "", errors.New("damaged workflow identity")
		}
		return c.Workflow, owned(s.db.ExecContext(ctx, "UPDATE jobs SET updated=? WHERE id=? AND claim=? AND workflow=?", s.now().UnixMilli(), c.ID, c.token, c.Workflow))
	}
	return c.ID, owned(s.db.ExecContext(ctx, "UPDATE jobs SET updated=?,workflow=id,phase='reserved' WHERE id=? AND claim=? AND workflow IS NULL AND phase='new'", s.now().UnixMilli(), c.ID, c.token))
}
