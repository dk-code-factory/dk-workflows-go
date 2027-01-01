package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// HistoryRun pins the workflow, revision and attempt ceiling from a completed
// run listing. A rerun during collection cannot expand this scan.
type HistoryRun struct {
	ID, Attempts, WorkflowID int
	Workflow, Head, Source   string
}

type HistoryListing struct {
	Runs     []HistoryRun
	Limited  bool
	Response value.Map
}

func HistoryRuns(ctx context.Context, api API, repo, workflow string, since time.Time, limit int) (HistoryListing, error) {
	if limit < 1 || limit > 100 {
		return HistoryListing{}, errors.New("history run limit must be 1..100")
	}
	endpoint := "repos/" + repo + "/actions/runs"
	if workflow != "" {
		if !actionWorkflowPath.MatchString(workflow) {
			return HistoryListing{}, errors.New("exact workflow path required")
		}
		endpoint = "repos/" + repo + "/actions/workflows/" + url.PathEscape(path.Base(workflow)) + "/runs"
	}
	since = since.UTC().Truncate(time.Second)
	query := url.Values{"status": {"completed"}, "created": {">=" + since.Format(time.RFC3339)}, "per_page": {fmt.Sprint(limit)}}
	raw, err := api.Call(ctx, "GET", endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return HistoryListing{}, err
	}
	rows := value.List(value.Obj(raw)["workflow_runs"])
	total := value.Int(value.Obj(raw)["total_count"])
	if rows == nil || len(rows) > limit || total < len(rows) || !value.Equal(total, value.Obj(raw)["total_count"]) {
		return HistoryListing{}, errors.New("incomplete Actions run list")
	}
	runs := []HistoryRun{}
	seen := map[int]bool{}
	for _, raw := range rows {
		row := value.Obj(raw)
		r := HistoryRun{ID: value.Int(row["id"]), Attempts: value.Int(row["run_attempt"]), WorkflowID: value.Int(row["workflow_id"]), Workflow: value.String(row["path"]), Head: value.String(row["head_sha"]), Source: value.String(value.Obj(row["head_repository"])["full_name"])}
		created, err := time.Parse(time.RFC3339, value.String(row["created_at"]))
		if err != nil || created.Before(since) || row["status"] != "completed" || r.ID <= 0 || seen[r.ID] || r.Attempts < 1 || r.WorkflowID <= 0 || !value.Equal(r.ID, row["id"]) || !value.Equal(r.Attempts, row["run_attempt"]) || !value.Equal(r.WorkflowID, row["workflow_id"]) || !strings.EqualFold(value.String(value.Obj(row["repository"])["full_name"]), repo) || len(r.Head) != 40 || strings.Trim(r.Head, "0123456789abcdef") != "" || !actionWorkflowPath.MatchString(r.Workflow) || workflow != "" && workflow != r.Workflow {
			return HistoryListing{}, errors.New("ambiguous Actions workflow history")
		}
		seen[r.ID] = true
		runs = append(runs, r)
	}
	return HistoryListing{Runs: runs, Limited: total > len(rows) || len(rows) == limit, Response: value.Obj(raw)}, nil
}

// One attempt may contain many jobs. Reuse only the exact live metadata,
// inventory and archive read for this attempt, never another attempt's logs.
type attemptReader struct {
	api                 API
	base                string
	metadata, inventory value.Map
	loaded              bool
	data                []byte
	truncated           bool
	err                 error
}

func (a *attemptReader) Call(ctx context.Context, method, endpoint string, body value.Map) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if method == "GET" && body == nil {
		switch endpoint {
		case a.base:
			return a.metadata, nil
		case a.base + "/jobs?per_page=100":
			return a.inventory, nil
		}
	}
	return nil, errors.New("unexpected attempt endpoint")
}
func (a *attemptReader) CIResource(ctx context.Context, endpoint string, limit int) ([]byte, bool, error) {
	reader, ok := a.api.(CIResourceAPI)
	if !ok || endpoint != a.base+"/logs" || limit != maxFlakeLogArchive {
		return nil, false, errors.New("bounded attempt logs required")
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if !a.loaded {
		a.data, a.truncated, a.err = reader.CIResource(ctx, endpoint, limit)
		a.loaded = true
	}
	return a.data, a.truncated, a.err
}

func HistoryAttempt(ctx context.Context, api API, repo string, r HistoryRun, attempt int) (*attemptReader, []any, string, error) {
	if attempt < 1 || attempt > r.Attempts {
		return nil, nil, "", errors.New("attempt outside historical run")
	}
	base := fmt.Sprintf("repos/%s/actions/runs/%d/attempts/%d", repo, r.ID, attempt)
	raw, err := api.Call(ctx, "GET", base, nil)
	if err != nil {
		return nil, nil, "", err
	}
	m := value.Obj(raw)
	if !value.Equal(m["id"], r.ID) || !value.Equal(m["run_attempt"], attempt) || !value.Equal(m["workflow_id"], r.WorkflowID) || m["path"] != r.Workflow || m["head_sha"] != r.Head || m["status"] != "completed" || !strings.EqualFold(value.String(value.Obj(m["repository"])["full_name"]), repo) || r.Source == "" || !strings.EqualFold(value.String(value.Obj(m["head_repository"])["full_name"]), r.Source) {
		return nil, nil, "", errors.New("historical attempt provenance changed")
	}
	raw, err = api.Call(ctx, "GET", base+"/jobs?per_page=100", nil)
	if err != nil {
		return nil, nil, "", err
	}
	inventory := value.Obj(raw)
	jobs := value.List(inventory["jobs"])
	if len(jobs) == 0 || len(jobs) > 100 || !value.Equal(inventory["total_count"], len(jobs)) {
		return nil, nil, "", errors.New("incomplete historical job inventory")
	}
	seen := map[int]bool{}
	for _, raw := range jobs {
		job := value.Obj(raw)
		id := value.Int(job["id"])
		if id < 1 || seen[id] || !value.Equal(id, job["id"]) || !value.Equal(job["run_id"], r.ID) || job["head_sha"] != r.Head || job["run_attempt"] != nil && !value.Equal(job["run_attempt"], attempt) || !value.Text(job["name"]) {
			return nil, nil, "", errors.New("ambiguous historical job identity")
		}
		seen[id] = true
	}
	reader := &attemptReader{api: api, base: base, metadata: m, inventory: inventory}
	return reader, jobs, value.MustDigest(value.Map{"run": m, "jobs": inventory}), nil
}

// Source returns the exact metadata and inventory behind the attempt digest.
func (a *attemptReader) Source() ([]byte, error) {
	return value.Canonical(value.Map{"run": a.metadata, "jobs": a.inventory})
}
