package workflow

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Increment when the archive or named-test reader changes. The digest of
// freshly read attempt metadata and jobs is part of every lookup.
const historyReaderVersion = 3
const maxHistoryCacheBytes = 8 << 20

func (s *historyScan) cachePath(run github.HistoryRun, attempt int, source string) string {
	key := value.MustDigest(value.Map{"reader": historyReaderVersion, "repo": s.collector.repository, "head": run.Head, "run": run.ID, "attempt": attempt, "workflow": run.Workflow, "job": s.job, "jobs": s.selectedJobs, "source": source})
	return filepath.Join(s.cache, key+".json")
}

func (s *historyScan) reuse(ctx context.Context, path, source string, run github.HistoryRun, attempt int, rows []any, item value.Map) bool {
	if s.cache == "" {
		return false
	}
	data, mode, err := storage.ReadRegular(path, maxHistoryCacheBytes)
	if err != nil || mode.Perm()&0077 != 0 {
		return false
	}
	envelope, err := value.Object(data)
	if err != nil {
		return false
	}
	record := value.Obj(envelope["record"])
	if record["key"] != filepath.Base(path) || record["source"] != source || envelope["digest"] != value.MustDigest(record) {
		return false
	}
	observations := value.List(record["observations"])
	jobs := map[int]value.Map{}
	for _, raw := range rows {
		row := value.Obj(raw)
		if s.includeJob(value.String(row["name"])) {
			jobs[value.Int(row["id"])] = row
		}
	}
	if len(jobs) == 0 || s.jobs+len(jobs) > historyJobLimit || len(observations) == 0 || len(observations) > historyObservationLimit {
		return false
	}
	selected := []any{}
	for _, raw := range observations {
		o := value.Obj(raw)
		proof := value.Obj(o["evidence"])
		job := jobs[value.Int(proof["job"])]
		if ctx.Err() != nil || job == nil || job["name"] != o["job"] || o["workflow"] != run.Workflow || value.Int(o["workflow_id"]) != run.WorkflowID || o["source_digest"] != source || proof["head"] != run.Head || value.Int(proof["run"]) != run.ID || value.Int(proof["attempt"]) != attempt || value.Int(proof["step"]) < 1 || !validHistoryDigest(value.String(proof["log_digest"])) {
			return false
		}
		if !value.Text(o["test"]) || o["outcome"] != "pass" && o["outcome"] != "fail" && o["outcome"] != "skip" {
			return false
		}
		if s.test == "" || s.test == o["test"] {
			selected = append(selected, raw)
		}
	}
	if len(s.observations)+len(selected) > historyObservationLimit {
		return false
	}
	if !s.verifySources(item, source, value.String(record["archive"])) {
		return false
	}
	for _, raw := range selected {
		row := value.Obj(raw)
		row["source_file"], row["archive_file"] = item["source_file"], item["archive_file"]
	}
	s.jobs += len(jobs)
	s.cached++
	s.observations = append(s.observations, selected...)
	return true
}

func validHistoryDigest(digest string) bool {
	return len(digest) == 64 && strings.Trim(digest, "0123456789abcdef") == ""
}

func (s *historyScan) saveAttempt(path, source, archive string, observations []any) (bool, error) {
	record := value.Map{"key": filepath.Base(path), "source": source, "archive": archive, "observations": observations}
	data, err := value.Canonical(value.Map{"record": record, "digest": value.MustDigest(record)})
	if err != nil {
		return false, err
	}
	if len(data) > maxHistoryCacheBytes {
		return false, nil
	}
	err = storage.Atomic(path, data)
	return err == nil, err
}
