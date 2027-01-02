package scheduler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var ErrIdle = errors.New("no eligible work")
var ErrConflict = errors.New("admission key already binds different work")
var ErrOwner = errors.New("inactive scheduler claim")
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var identifier = regexp.MustCompile(`^[a-f0-9]{32}$`)

// Spec is assembled by the controller after policy and resource resolution.
// Branch is a short ref name. Jobs may reserve both a PR and its source branch.
type Spec struct {
	Trigger          *Trigger  `json:"trigger,omitempty"`
	Repository       string    `json:"repository"`
	Key              string    `json:"key"`
	Policy           string    `json:"policy"`
	PR               int       `json:"pr,omitempty"`
	Branch           string    `json:"branch,omitempty"`
	BranchRepository string    `json:"branch_repository,omitempty"`
	Priority         int       `json:"priority"`
	Depends          []string  `json:"depends,omitempty"`
	Input            value.Map `json:"input"`
}
type Job struct {
	Sequence   int64  `json:"sequence"`
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Priority   int    `json:"priority"`
	Created    int64  `json:"created_ms"`
	Updated    int64  `json:"updated_ms"`
	State      string `json:"state"`
	Workflow   string `json:"workflow,omitempty"`
}
type Claim struct {
	Recovering bool `json:"-"`
	Admitted   bool `json:"-"`
	Job
	Spec  Spec `json:"-"`
	token string
}

func canonical(repo string) bool {
	subject, err := tasks.RepositoryIdentity(repo)
	return err == nil && subject["repository"] == repo && strings.HasPrefix(repo, "github.com/")
}
func validBranch(branch string) bool {
	if !utf8.ValidString(branch) || len(branch) > 1024 || strings.HasPrefix(branch, "refs/") || strings.HasPrefix(branch, "-") || strings.HasSuffix(branch, ".") || branch == "@" || branch == "HEAD" || strings.Contains(branch, "@{") || strings.Contains(branch, "..") || strings.ContainsAny(branch, "~^:?*[\\") {
		return false
	}
	for _, r := range branch {
		if r <= 32 || r == 127 {
			return false
		}
	}
	for _, part := range strings.Split(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
func (s Spec) encode() ([]byte, []string, error) {
	if !canonical(s.Repository) || !digest.MatchString(s.Policy) || s.Key == "" || len(s.Key) > 256 || !utf8.ValidString(s.Key) || strings.TrimSpace(s.Key) != s.Key || strings.ContainsRune(s.Key, 0) || s.Input == nil || s.Priority < 0 || s.Priority > 9 || s.PR < 0 || len(s.Depends) > 128 {
		return nil, nil, errors.New("invalid job admission")
	}
	var resources []string
	if s.PR != 0 {
		resources = append(resources, value.MustDigest([]any{"pr", s.Repository, s.PR}))
	}
	if s.Branch != "" {
		if s.BranchRepository == "" {
			s.BranchRepository = s.Repository
		}
		if !canonical(s.BranchRepository) || !validBranch(s.Branch) {
			return nil, nil, errors.New("invalid branch identity")
		}
		resources = append(resources, value.MustDigest([]string{"branch", s.BranchRepository, s.Branch}))
	} else if s.BranchRepository != "" {
		return nil, nil, errors.New("missing branch")
	}
	s.Depends = slices.Clone(s.Depends)
	slices.Sort(s.Depends)
	for i, id := range s.Depends {
		if !identifier.MatchString(id) || i > 0 && id == s.Depends[i-1] {
			return nil, nil, errors.New("invalid dependency")
		}
	}
	raw, err := value.Canonical(s)
	if err != nil || len(raw) > 2<<20 {
		return nil, nil, errors.New("invalid or oversized job payload")
	}
	return raw, resources, nil
}

const columns = "seq,id,repo,priority,created,updated,state,coalesce(workflow,'')"

func (j *Job) fields() []any {
	return []any{&j.Sequence, &j.ID, &j.Repository, &j.Priority, &j.Created, &j.Updated, &j.State, &j.Workflow}
}

// Submit returns the original job on exact replay, including after completion.
func (s *Store) Submit(ctx context.Context, spec Spec) (Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	job, err := s.submit(ctx, tx, spec)
	if err != nil {
		return Job{}, err
	}
	return job, tx.Commit()
}

func (s *Store) submit(ctx context.Context, tx *sql.Tx, spec Spec) (Job, error) {
	raw, resources, err := spec.encode()
	if err != nil {
		return Job{}, err
	}
	var job Job
	var prior string
	err = tx.QueryRowContext(ctx, "SELECT "+columns+",digest FROM jobs WHERE repo=? AND admission=?", spec.Repository, spec.Key).Scan(append(job.fields(), &prior)...)
	if err == nil {
		if prior != value.Hash(raw) {
			return Job{}, ErrConflict
		}
		return job, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Job{}, err
	}
	var mode string
	if err = tx.QueryRowContext(ctx, "SELECT mode FROM settings WHERE singleton=1").Scan(&mode); err != nil {
		return Job{}, err
	}
	if mode == "draining" {
		return Job{}, errors.New("scheduler is draining")
	}
	now := s.now().UnixMilli()
	id := tasks.ID()
	err = tx.QueryRowContext(ctx, `INSERT INTO jobs(id,repo,admission,digest,spec,priority,created,updated,state)
 VALUES(?,?,?,?,?,?,?,?,'queued') RETURNING `+columns, id, spec.Repository, spec.Key, value.Hash(raw), raw, spec.Priority, now, now).Scan(job.fields()...)
	if err != nil {
		return Job{}, err
	}
	// Only already accepted predecessors can be referenced. Edges are immutable
	// and point to older rows, excluding cycles by construction.
	for _, dep := range spec.Depends {
		if _, err = tx.ExecContext(ctx, "INSERT INTO dependencies VALUES(?,?)", id, dep); err != nil {
			return Job{}, err
		}
	}
	// Issue publication can expose the new branch while its original
	// workflow is still repairing it. Reserve the generated branch from
	// admission through completion, including interrupted recovery.
	if spec.Trigger != nil && spec.Trigger.Kind == "issue" || spec.Input["managed_workspace"] == true && spec.Input["development"] != nil {
		generated := value.MustDigest([]string{"branch", spec.Repository, "dk-workflows/" + id})
		if !slices.Contains(resources, generated) {
			resources = append(resources, generated)
		}
	}
	for _, resource := range resources {
		if _, err = tx.ExecContext(ctx, "INSERT INTO resources VALUES(?,?)", id, resource); err != nil {
			return Job{}, err
		}
	}
	return job, nil
}

// A minute of waiting offsets one priority level. Once an old job reaches the
// highest priority, later arrivals cannot displace it. Skip ineligible rows.
const next = `SELECT ` + columns + `,spec,digest,recovering,phase='admitted' FROM jobs j
 WHERE state='queued'
 AND (SELECT mode='active' AND capacity>(SELECT count(*) FROM jobs WHERE state='running') FROM settings WHERE singleton=1)
 AND NOT EXISTS(SELECT 1 FROM dependencies d JOIN jobs p ON p.id=d.predecessor LEFT JOIN children child ON child.job=p.id LEFT JOIN pull_jobs link ON link.job=p.id
 LEFT JOIN merged m ON m.repo=link.repo AND m.pr=link.pr
 WHERE d.job=j.id AND (p.state!='succeeded' OR (child.require_merge=1 AND m.revision IS NULL)))
 AND NOT EXISTS(SELECT 1 FROM resources r JOIN resources other USING(resource)
 JOIN jobs active ON active.id=other.job WHERE r.job=j.id AND active.id!=j.id AND (active.state IN ('running','interrupted') OR (active.state='queued' AND active.recovering=1)))
 ORDER BY recovering DESC,min(9,priority+max(0,?-created)/60000) DESC,seq LIMIT 1`

func (s *Store) Claim(ctx context.Context) (Claim, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Claim{}, err
	}
	defer tx.Rollback()
	var c Claim
	var raw []byte
	var hash string
	now := s.now().UnixMilli()
	err = tx.QueryRowContext(ctx, next, now).Scan(append(c.fields(), &raw, &hash, &c.Recovering, &c.Admitted)...)
	if errors.Is(err, sql.ErrNoRows) {
		return Claim{}, ErrIdle
	}
	if err != nil {
		return Claim{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if hash != value.Hash(raw) || decoder.Decode(&c.Spec) != nil || c.Spec.Repository != c.Repository || c.Spec.Priority != c.Priority {
		return Claim{}, errors.New("damaged job payload")
	}
	c.token = tasks.ID()
	c.State, c.Updated = "running", now
	if _, err = tx.ExecContext(ctx, "UPDATE jobs SET claim=?,state='running',updated=? WHERE id=?", c.token, now, c.ID); err != nil {
		return Claim{}, err
	}
	if err = tx.Commit(); err != nil {
		return Claim{}, err
	}
	return c, nil
}

func owned(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrOwner
	}
	return nil
}
func (s *Store) Bind(ctx context.Context, c Claim, workflow string) error {
	if !identifier.MatchString(workflow) {
		return errors.New("invalid workflow ID")
	}
	return owned(s.db.ExecContext(ctx, "UPDATE jobs SET workflow=?,phase='admitted',updated=? WHERE id=? AND claim=? AND (workflow IS NULL OR workflow=?)", workflow, s.now().UnixMilli(), c.ID, c.token, workflow))
}
func (s *Store) Finish(ctx context.Context, c Claim, state string) error {
	switch state {
	case "succeeded", "failed", "blocked", "interrupted", "canceled":
	default:
		return errors.New("invalid disposition")
	}
	return owned(s.db.ExecContext(ctx, "UPDATE jobs SET state=?,updated=?,claim=NULL WHERE id=? AND claim=?", state, s.now().UnixMilli(), c.ID, c.token))
}
func (s *Store) Get(ctx context.Context, id string) (Job, error) {
	var j Job
	err := s.db.QueryRowContext(ctx, "SELECT "+columns+" FROM jobs WHERE id=?", id).Scan(j.fields()...)
	return j, err
}
func (s *Store) List(ctx context.Context, after int64, limit int) ([]Job, error) {
	if after < 0 || limit < 1 || limit > 200 {
		return nil, errors.New("invalid queue page")
	}
	return s.readJobs(ctx, after, limit)
}

// Snapshot returns only public queue fields from a single SQLite read.
// Never return a truncated prefix as a complete trial.
func (s *Store) Snapshot(ctx context.Context) ([]Job, error) {
	const limit = 10000
	jobs, err := s.readJobs(ctx, 0, limit+1)
	if len(jobs) > limit {
		return nil, errors.New("queue exceeds 10000 jobs for a single export")
	}
	return jobs, err
}

func (s *Store) readJobs(ctx context.Context, after int64, limit int) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+columns+" FROM jobs WHERE seq>? ORDER BY seq LIMIT ?", after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []Job{}
	for rows.Next() {
		var j Job
		if err := rows.Scan(j.fields()...); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// Trigger is supplied only by a trusted event controller, never by submit.
type Trigger struct {
	Updated int64  `json:"updated,omitempty"`
	Kind    string `json:"kind"`
	Number  int    `json:"number"`
	Source  string `json:"source"`
}

func (s *Store) Submitted(ctx context.Context, repo, key string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM jobs WHERE repo=? AND admission=?)", repo, key).Scan(&found)
	return found, err
}
