package github

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// RetryChanges includes patch metadata in the capture digest, but exposes
// only the file summary to the caller.
func RetryChanges(ctx context.Context, api API, p Pull) ([]any, string, error) {
	base := fmt.Sprintf("repos/%s/pulls/%d", p.Repository, p.Number)
	count := func() (int, error) {
		raw, err := api.Call(ctx, "GET", base, nil)
		if err != nil {
			return 0, err
		}
		live, err := decodePullMetadata(p.Host+"/"+p.Repository, p.URL, raw)
		n := value.Int(value.Obj(raw)["changed_files"])
		if err != nil || !live.lifecycleComplete || live.State != "open" || live.Merged || live.Head != p.Head || live.Base != p.Base || live.HeadRef != p.HeadRef || live.BaseRef != p.BaseRef || live.BaseRepositoryID != p.BaseRepositoryID || live.HeadRepositoryID != p.HeadRepositoryID || live.HeadRepository != p.HeadRepository || n < 0 || n >= 3000 || !value.Equal(value.Obj(raw)["changed_files"], n) {
			return 0, errors.New("PR revisions or complete file count unavailable")
		}
		return n, nil
	}
	n, err := count()
	if err != nil {
		return nil, "", err
	}
	changes := []any{}
	hashes := []string{}
	seen := map[string]bool{}
	for page := 1; page <= 30; page++ {
		raw, err := api.Call(ctx, "GET", fmt.Sprintf("%s/files?per_page=100&page=%d", base, page), nil)
		rows := value.List(raw)
		if err != nil || rows == nil || len(rows) > 100 || len(rows)+len(changes) > n {
			return nil, "", errors.New("incomplete PR change pagination")
		}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return nil, "", err
			}
			file := value.Obj(row)
			name := value.String(file["filename"])
			if name == "" || seen[name] {
				return nil, "", errors.New("ambiguous changed file")
			}
			seen[name] = true
			hashes = append(hashes, value.MustDigest(file))
			changes = append(changes, value.Map{"filename": name, "status": file["status"], "additions": file["additions"], "deletions": file["deletions"]})
		}
		if len(rows) < 100 {
			break
		}
	}
	latest, err := count()
	if err != nil || latest != n || len(changes) != n {
		return nil, "", errors.New("PR changes moved or incomplete")
	}
	return changes, value.MustDigest(hashes), nil
}

type RetryEvidence struct {
	Source        value.Map
	Jobs, Members []any
	Archive       []byte
}

func retryFailure(v any) bool { return v == "failure" || v == "timed_out" }

// RetryAttempt checks the entire job inventory, including jobs that have no
// corresponding displayed check. Archive members are listed, never extracted.
func RetryAttempt(ctx context.Context, api API, p Pull, id int, linked map[int]string) (RetryEvidence, error) {
	var result RetryEvidence
	endpoint := fmt.Sprintf("repos/%s/actions/runs/%d", p.Repository, id)
	current := func() (HistoryRun, error) {
		raw, err := api.Call(ctx, "GET", endpoint, nil)
		m := value.Obj(raw)
		run := HistoryRun{ID: id, Attempts: value.Int(m["run_attempt"]), WorkflowID: value.Int(m["workflow_id"]), Workflow: value.String(m["path"]), Source: p.HeadRepository, Head: p.Head}
		if err != nil || id < 1 || !value.Equal(m["id"], id) || run.Attempts < 1 || run.WorkflowID < 1 || !actionWorkflowPath.MatchString(run.Workflow) || m["status"] != "completed" || !retryFailure(m["conclusion"]) || m["head_sha"] != p.Head {
			return HistoryRun{}, errors.New("current failed attempt unavailable")
		}
		return run, nil
	}
	run, err := current()
	if err != nil {
		return result, err
	}
	source, rows, _, err := HistoryAttempt(ctx, api, p.Repository, run, run.Attempts)
	if err != nil {
		return result, err
	}

	if !retryFailure(source.metadata["conclusion"]) {
		return result, errors.New("attempt conclusion changed")
	}
	dirs := map[string]int{}
	for _, raw := range rows {
		dirs[actionLogDirectory(value.String(value.Obj(raw)["name"]))]++
	}
	matched := 0
	for _, raw := range rows {
		job := value.Obj(raw)
		name, jobID := value.String(job["name"]), value.Int(job["id"])
		if job["status"] != "completed" {
			return result, errors.New("unfinished attempt job")
		}
		if want, ok := linked[jobID]; ok {
			if want != name || !retryFailure(job["conclusion"]) {
				return result, errors.New("linked job changed")
			}
			matched++
		}
		if !retryFailure(job["conclusion"]) {
			continue
		}
		dir := actionLogDirectory(name)
		if dirs[dir] != 1 || dir == "." || dir == ".." {
			return result, errors.New("ambiguous failed job directory")
		}
		steps := []any{}
		for _, s := range value.List(job["steps"]) {
			step := value.Obj(s)
			if retryFailure(step["conclusion"]) {
				steps = append(steps, step["name"])
			}
		}
		result.Jobs = append(result.Jobs, value.Map{"job_id": jobID, "job": name, "failed_steps": steps, "log_directory": dir})
	}
	if matched != len(linked) || matched == 0 {
		return result, errors.New("failed check absent from current attempt")
	}
	data, large, err := source.CIResource(ctx, source.base+"/logs", maxFlakeLogArchive)
	if err != nil || large {
		return result, errors.New("failed attempt logs missing or oversized")
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) == 0 || len(z.File) > 4096 {
		return result, errors.New("invalid failed run archive")
	}
	seen := map[string]bool{}
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() || seen[f.Name] || path.Clean(f.Name) != f.Name || strings.ContainsAny(f.Name, "\\\x00") || strings.HasPrefix(f.Name, "/") || strings.HasPrefix(f.Name, "../") {
			return result, errors.New("ambiguous log archive member")
		}
		seen[f.Name] = true
		result.Members = append(result.Members, f.Name)
	}
	if len(result.Members) == 0 {
		return result, errors.New("empty log archive")
	}
	if latest, err := current(); err != nil || latest != run {
		return result, errors.New("retry attempt changed during capture")
	}
	result.Source = value.Map{"run": source.metadata, "jobs": rows}
	result.Archive = data
	return result, nil
}
