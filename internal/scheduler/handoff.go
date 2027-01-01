package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const handoffSchema = `
CREATE TABLE pull_jobs(
 job TEXT PRIMARY KEY REFERENCES jobs(id),
 repo TEXT NOT NULL, pr INTEGER NOT NULL, issue INTEGER NOT NULL,
 source TEXT NOT NULL, policy TEXT NOT NULL
) STRICT;
CREATE INDEX tracked_pr ON pull_jobs(repo,pr);
CREATE TABLE merged(
 repo TEXT NOT NULL, pr INTEGER NOT NULL, revision BLOB NOT NULL,
 PRIMARY KEY(repo,pr)
) STRICT;
PRAGMA user_version=8;`

func (s *Store) TrackPull(ctx context.Context, c Claim, n int) error {
	t := c.Spec.Trigger
	if t == nil && strings.HasPrefix(c.Spec.Key, "parent:") {
		if c.Spec.PR != 0 && c.Spec.PR != n {
			return errors.New("parent PR changed")
		}
		t = &Trigger{Kind: "issue", Source: value.MustDigest(c.Spec.Input)}
	}
	if n <= 0 || t == nil || !digest.MatchString(t.Source) || !digest.MatchString(c.Spec.Policy) {
		return errors.New("invalid tracked PR")
	}
	issue := 0
	if t.Kind == "regression" {
		issue = 0
	} else if t.Kind == "issue" {
		issue = t.Number
	} else if t.Kind != "pull" || n != t.Number || c.Spec.PR != n {
		return errors.New("unexpected PR association")
	}
	return owned(s.db.ExecContext(ctx, `INSERT INTO pull_jobs(job,repo,pr,issue,source,policy)
 SELECT id,repo,?,?,?,? FROM jobs WHERE id=? AND repo=? AND claim=? AND phase='admitted'
 ON CONFLICT(job) DO UPDATE SET source=excluded.source WHERE pull_jobs.source=excluded.source AND pull_jobs.policy=excluded.policy AND pull_jobs.pr=excluded.pr AND pull_jobs.issue=excluded.issue`, n, issue, t.Source, c.Spec.Policy, c.ID, c.Repository, c.token))
}

func (s *Store) NeedsMerge(ctx context.Context, repo string, n int) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pull_jobs LEFT JOIN merged USING(repo,pr) WHERE repo=? AND pr=? AND revision IS NULL)`, repo, n).Scan(&found)
	return found, err
}

func (s *Store) SaveMerge(ctx context.Context, repo string, n int, row value.Map) error {
	if row["pr"] != fmt.Sprintf("https://%s/pull/%d", repo, n) || !value.Text(row["commit"]) || !value.Text(row["head"]) {
		return errors.New("invalid merge identity")
	}
	raw, err := value.Canonical(row)
	if err != nil {
		return err
	}
	return owned(s.db.ExecContext(ctx, `INSERT INTO merged(repo,pr,revision) SELECT repo,pr,? FROM pull_jobs WHERE repo=? AND pr=? LIMIT 1
 ON CONFLICT(repo,pr) DO UPDATE SET revision=excluded.revision WHERE merged.revision=excluded.revision`, raw, repo, n))
}

func (s *Store) Handoff(ctx context.Context, id string) (value.Map, error) {
	var repo, source, policy, result, evidence, correction string
	var n, issue int
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT repo,pr,issue,source,policy,revision,coalesce(result,''),coalesce(evidence,''),coalesce(correction,'') FROM pull_jobs LEFT JOIN merged USING(repo,pr) WHERE job=?`, id).Scan(&repo, &n, &issue, &source, &policy, &raw, &result, &evidence, &correction)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	status := value.Map{"repository": repo, "number": n, "source": source, "policy": policy}
	if issue > 0 {
		status["issue"] = issue
	}
	if raw != nil {
		revision, err := value.Object(raw)
		if err != nil {
			return nil, err
		}
		status["merged"] = revision
		status["post_merge"] = value.Map{"result": result, "evidence": evidence, "correction": correction}
	}
	return status, nil
}
