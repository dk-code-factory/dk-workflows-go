package scheduler

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const monitorSchema = `
ALTER TABLE merged ADD COLUMN result TEXT NOT NULL DEFAULT 'pending';
ALTER TABLE merged ADD COLUMN evidence TEXT NOT NULL DEFAULT '';
ALTER TABLE merged ADD COLUMN checked INTEGER NOT NULL DEFAULT 0;
ALTER TABLE merged ADD COLUMN correction TEXT REFERENCES jobs(id);
PRAGMA user_version=10;`

type Watch struct {
	Number     int
	Revision   value.Map
	Correction string
}

func (s *Store) Watches(ctx context.Context, repo string) ([]Watch, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT pr,revision,coalesce(correction,'') FROM merged WHERE repo=? AND result!='success' ORDER BY checked,pr LIMIT 16", repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Watch
	for rows.Next() {
		var w Watch
		var raw []byte
		if err = rows.Scan(&w.Number, &raw, &w.Correction); err != nil {
			return nil, err
		}
		w.Revision, err = value.Object(raw)
		if err != nil {
			return nil, err
		}
		result = append(result, w)
	}
	return result, rows.Err()
}

func (s *Store) ObserveMerge(ctx context.Context, repo string, w Watch, result, evidence string, correction *Spec) error {
	if result != "success" && result != "failure" && result != "pending" || !digest.MatchString(evidence) {
		return errors.New("invalid merge observation")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var job any
	if correction != nil {
		if result != "failure" || correction.Repository != repo || correction.Trigger == nil || correction.Trigger.Kind != "regression" || correction.Trigger.Number != w.Number {
			return errors.New("invalid regression admission")
		}
		j, err := s.submit(ctx, tx, *correction)
		if err != nil {
			return err
		}
		job = j.ID
	}
	raw, err := value.Canonical(w.Revision)
	if err != nil {
		return err
	}
	if err = owned(tx.ExecContext(ctx, `UPDATE merged SET result=?,evidence=?,checked=?,correction=coalesce(correction,?)
 WHERE repo=? AND pr=? AND revision=? AND result!='success' AND coalesce(correction,'')=?`, result, evidence, s.now().UnixMilli(), job, repo, w.Number, raw, w.Correction)); err != nil {
		return err
	}
	return tx.Commit()
}
