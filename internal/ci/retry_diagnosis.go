package ci

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func retryRows(rows any, key string, count int) (map[int]value.Map, error) {
	list := value.List(rows)
	if list == nil || len(list) != count {
		return nil, errors.New("diagnose every failed workflow and job")
	}
	result := map[int]value.Map{}
	for _, raw := range list {
		row := value.Obj(raw)
		id := value.Int(row[key])
		if id <= 0 || !value.Equal(row[key], id) || result[id] != nil {
			return nil, errors.New("retry diagnoses require unique positive identities")
		}
		result[id] = row
	}
	return result, nil
}

func retryArchive(file string) (map[string]*zip.File, error) {
	data, mode, err := storage.ReadRegular(file, 1<<20)
	if err != nil || mode&0077 != 0 || filepath.Base(file) != value.Hash(data)+".zip" {
		return nil, errors.New("failed attempt archive unavailable or damaged")
	}
	bundle, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	members := map[string]*zip.File{}
	for _, member := range bundle.File {
		if members[member.Name] != nil {
			return nil, errors.New("ambiguous log archive member")
		}
		members[member.Name] = member
	}
	return members, nil
}

func checkCitations(ctx context.Context, members map[string]*zip.File, dir string, refs []any, remaining *int64) error {
	if len(refs) == 0 || len(refs) > 32 {
		return errors.New("require 1..32 exact log citations for each unrelated job")
	}
	for _, raw := range refs {
		if err := ctx.Err(); err != nil {
			return err
		}
		ref := value.Obj(raw)
		name, quote := value.String(ref["member"]), value.String(ref["excerpt"])
		member := members[name]
		if member == nil || !member.Mode().IsRegular() || !strings.HasPrefix(name, dir+"/") || strings.TrimSpace(quote) == "" || member.UncompressedSize64 > 10<<20 || int64(member.UncompressedSize64) > *remaining {
			return errors.New("missing, foreign or oversized retry log citation")
		}
		stream, err := member.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(stream, int64(member.UncompressedSize64)+1))
		stream.Close()
		*remaining -= int64(len(data))
		if err != nil || len(data) != int(member.UncompressedSize64) || !utf8.Valid(data) || !bytes.Contains(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), []byte(quote)) {
			return errors.New("citation does not match retained failed job log")
		}
	}
	return nil
}

// RetryDiagnoses validates the entire handoff before preparing any intent.
// Only controller-produced inspection data supplies paths and job directories.
func RetryDiagnoses(ctx context.Context, inspection, diagnosis value.Map) ([]value.Map, []any, error) {
	if !value.Text(inspection["capture"]) || !value.Equal(diagnosis["capture"], inspection["capture"]) {
		return nil, nil, errors.New("retry capture changed")
	}
	runs := value.List(inspection["runs"])
	supplied, err := retryRows(diagnosis["runs"], "run_id", len(runs))
	if err != nil {
		return nil, nil, err
	}
	eligible := []value.Map{}
	blockers := append([]any{}, value.List(inspection["blockers"])...)
	remaining := int64(64 << 20)
	for _, raw := range runs {
		run := value.Obj(raw)
		assessment := supplied[value.Int(run["run_id"])]
		if assessment == nil || !value.Equal(assessment["attempt"], run["attempt"]) {
			return nil, nil, errors.New("retry attempt changed")
		}
		expected := value.List(run["jobs"])
		jobs, err := retryRows(assessment["jobs"], "job_id", len(expected))
		if err != nil || len(jobs) == 0 {
			return nil, nil, errors.New("diagnose every failed job, including hidden jobs")
		}
		members, err := retryArchive(value.String(run["archive_file"]))
		if err != nil {
			return nil, nil, err
		}
		allowed := true
		ordered := []any{}
		for _, item := range expected {
			source := value.Obj(item)
			job := jobs[value.Int(source["job_id"])]
			if !value.Text(job["reason"]) || !value.Text(job["change_comparison"]) {
				return nil, nil, errors.New("each failed job requires a reason and PR change comparison")
			}
			switch job["verdict"] {
			case "unrelated", "ambiguous", "caused_by_pr":
			default:
				return nil, nil, errors.New("invalid failed job verdict")
			}
			if job["verdict"] != "unrelated" || job["retryable"] != true {
				allowed = false
				blockers = append(blockers, value.Map{"run_id": run["run_id"], "job_id": source["job_id"], "reason": job["reason"], "verdict": job["verdict"]})
				continue
			}
			if err := checkCitations(ctx, members, value.String(source["log_directory"]), value.List(job["log_evidence"]), &remaining); err != nil {
				return nil, nil, err
			}
			ordered = append(ordered, job)
		}
		if allowed {
			eligible = append(eligible, value.Map{"run_id": run["run_id"], "attempt": run["attempt"], "head": inspection["head"], "diagnosis": value.Map{"capture": run["capture"], "jobs": ordered, "archive_file": run["archive_file"], "source_file": run["source_file"]}})
		}
	}
	return eligible, blockers, ctx.Err()
}
