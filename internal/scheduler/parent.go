package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const parentSchema = `
CREATE TABLE parents(id TEXT PRIMARY KEY, admission TEXT UNIQUE NOT NULL, digest TEXT NOT NULL) STRICT;
CREATE TABLE children(parent TEXT NOT NULL REFERENCES parents(id), job TEXT UNIQUE NOT NULL REFERENCES jobs(id),
 require_merge INTEGER NOT NULL CHECK(require_merge IN (0,1)), PRIMARY KEY(parent,job)) STRICT;
PRAGMA user_version=9;`

type Child struct {
	Spec         Spec
	After        []string
	RequireMerge bool
}

// Coordinate commits the entire graph together. Only earlier children can
// be dependencies. Each child has an independent resolved admission.
func (s *Store) Coordinate(ctx context.Context, key string, children []Child) (string, error) {
	if len(children) < 2 || len(children) > 64 || key == "" || strings.TrimSpace(key) != key || len(key) > 200 {
		return "", errors.New("expected parent key and 2 to 64 children")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var id, prior string
	hash := value.MustDigest(children)
	err = tx.QueryRowContext(ctx, "SELECT id,digest FROM parents WHERE admission=?", key).Scan(&id, &prior)
	if err == nil {
		if prior != hash {
			return "", ErrConflict
		}
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	id = tasks.ID()
	if _, err = tx.ExecContext(ctx, "INSERT INTO parents VALUES(?,?,?)", id, key, hash); err != nil {
		return "", err
	}
	jobs := map[string]string{}
	for _, child := range children {
		spec := child.Spec
		if jobs[spec.Repository] != "" || len(spec.Depends) > 0 || spec.Trigger != nil {
			return "", errors.New("each repository needs a distinct direct child")
		}
		for _, repo := range child.After {
			if jobs[repo] == "" {
				return "", errors.New("dependency must name an earlier repository")
			}
			spec.Depends = append(spec.Depends, jobs[repo])
		}
		// Namespace internally. No direct submit can acquire a parent's key.
		spec.Key = "parent:" + id
		job, err := s.submit(ctx, tx, spec)
		if err != nil {
			return "", err
		}
		jobs[spec.Repository] = job.ID
		if _, err = tx.ExecContext(ctx, "INSERT INTO children VALUES(?,?,?)", id, job.ID, child.RequireMerge); err != nil {
			return "", err
		}
	}
	return id, tx.Commit()
}

func (s *Store) Parent(ctx context.Context, id string) (value.Map, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT j.id,j.repo,j.state,coalesce(j.workflow,''),c.require_merge,coalesce(l.pr,0),m.revision,
 EXISTS(SELECT 1 FROM dependencies d JOIN jobs p ON p.id=d.predecessor WHERE d.job=j.id AND p.state IN ('blocked','failed','interrupted','canceled'))
 FROM children c JOIN jobs j ON j.id=c.job LEFT JOIN pull_jobs l ON l.job=j.id LEFT JOIN merged m ON m.repo=l.repo AND m.pr=l.pr WHERE c.parent=? ORDER BY j.seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []any{}
	completed, blocked := 0, 0
	for rows.Next() {
		var job, repo, state, workflow string
		var required, dependency bool
		var n int
		var raw []byte
		if err = rows.Scan(&job, &repo, &state, &workflow, &required, &n, &raw, &dependency); err != nil {
			return nil, err
		}
		item := value.Map{"job": job, "repository": repo, "state": state, "workflow": workflow, "require_merge": required, "dependency_blocked": dependency}
		if n > 0 {
			item["pr"] = n
		}
		if raw != nil {
			revision, err := value.Object(raw)
			if err != nil {
				return nil, err
			}
			item["merged"] = revision
		}
		switch state {
		case "succeeded":
			if required && raw == nil {
				item["state"] = "awaiting_merge"
			} else {
				completed++
			}
		case "failed", "blocked", "interrupted", "canceled":
			blocked++
		case "queued":
			if dependency {
				blocked++
			}
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	state := "running"
	switch {
	case completed == len(items):
		state = "succeeded"
	case completed > 0:
		state = "partial"
	case blocked > 0:
		state = "blocked"
	}
	return value.Map{"id": id, "state": state, "complete": completed == len(items), "completed": completed, "blocked": blocked, "children": items}, nil
}
