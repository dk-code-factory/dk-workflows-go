package github

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const maxFlakeLogArchive = 1 << 20
const maxFlakeStepLog = 128 << 10

// FlakeReadLimits exposes the same byte bounds enforced during collection.
func FlakeReadLimits() value.Map {
	return value.Map{"archive_bytes": maxFlakeLogArchive, "report_bytes": maxFlakeStepLog}
}

var actionWorkflowPath = regexp.MustCompile(`^\.github/workflows/[A-Za-z0-9_.-]+\.ya?ml$`)

type FlakeJob struct {
	Head, HeadRepository, Workflow, Job, Conclusion, CompletedAt string
	WorkflowID, Run, Attempt, JobID                              int
	Steps                                                        []FlakeStep
}

type FlakeStep struct {
	ArchiveMember string
	Name          string
	Number        int
	Conclusion    string
	Log           []byte
}

type attemptSourceKey struct{}

// WithAttemptSources observes validated current-attempt metadata before
// download and the bounded archive before parsing. The observer must not
// change the data or use it to authorize a decision.
func WithAttemptSources(ctx context.Context, save func(value.Map, []byte) error) context.Context {
	return context.WithValue(ctx, attemptSourceKey{}, save)
}

// FlakeAttempt resolves the exact attempt rather than the workflow run's
// current jobs, which can change when someone reruns it. Only one uniquely
// identified job's bounded step logs are opened.
func FlakeAttempt(ctx context.Context, api API, repo string, run, attempt, jobID int) (FlakeJob, error) {
	return flakeAttempt(ctx, api, repo, run, attempt, jobID, true)
}

// AttemptJob reads the same attempt identity without fetching logs. Only
// job-wide policy can be evaluated without per-step evidence.
func AttemptJob(ctx context.Context, api API, repo string, run, attempt, jobID int) (FlakeJob, error) {
	return flakeAttempt(ctx, api, repo, run, attempt, jobID, false)
}

func flakeAttempt(ctx context.Context, api API, repo string, run, attempt, jobID int, logs bool) (FlakeJob, error) {
	var result FlakeJob
	resources, ok := api.(CIResourceAPI)
	if logs && !ok || run <= 0 || attempt <= 0 || jobID <= 0 {
		return result, errors.New("exact flake job and bounded attempt logs required")
	}
	base := fmt.Sprintf("repos/%s/actions/runs/%d/attempts/%d", repo, run, attempt)
	raw, err := api.Call(ctx, "GET", base, nil)
	if err != nil {
		return result, err
	}
	a := value.Obj(raw)
	head, workflow := value.String(a["head_sha"]), value.String(a["path"])
	headRepository := value.String(value.Obj(a["head_repository"])["full_name"])
	remote, identityErr := RemoteIdentity("https://github.com/" + headRepository + ".git")
	if !value.Equal(a["id"], run) || !value.Equal(a["run_attempt"], attempt) || a["status"] != "completed" ||
		(len(head) != 40 || strings.Trim(head, "0123456789abcdef") != "") || !actionWorkflowPath.MatchString(workflow) || value.Int(a["workflow_id"]) <= 0 ||
		!strings.EqualFold(value.String(value.Obj(a["repository"])["full_name"]), repo) ||
		identityErr != nil || !strings.EqualFold(remote, "github.com/"+headRepository) {
		return result, errors.New("exact completed workflow attempt provenance unavailable")
	}
	raw, err = api.Call(ctx, "GET", base+"/jobs?per_page=100", nil)
	if err != nil {
		return result, err
	}
	rows := value.List(value.Obj(raw)["jobs"])
	if len(rows) == 0 || len(rows) > 100 || !value.Equal(value.Obj(raw)["total_count"], len(rows)) {
		return result, errors.New("attempt job inventory unavailable or exceeds limit")
	}
	var job value.Map
	seen := map[int]bool{}
	for _, row := range rows {
		m := value.Obj(row)
		id := value.Int(m["id"])
		if id <= 0 || seen[id] || !value.Text(m["name"]) || !value.Equal(m["run_id"], run) ||
			(m["run_attempt"] != nil && !value.Equal(m["run_attempt"], attempt)) || m["head_sha"] != head {
			return result, errors.New("ambiguous or stale attempt job")
		}
		seen[id] = true
		if id == jobID {
			job = m
		}
	}
	result = FlakeJob{Head: head, HeadRepository: headRepository, Workflow: workflow, WorkflowID: value.Int(a["workflow_id"]), Run: run, Attempt: attempt, JobID: jobID,
		Job: value.String(job["name"]), Conclusion: value.String(job["conclusion"]), CompletedAt: value.String(job["completed_at"])}
	if job["status"] != "completed" || !value.Text(job["completed_at"]) ||
		(result.Conclusion != "success" && result.Conclusion != "failure") {
		return FlakeJob{}, errors.New("attempt job has no supported terminal conclusion")
	}
	save, _ := ctx.Value(attemptSourceKey{}).(func(value.Map, []byte) error)
	if save != nil {
		if err := save(value.Map{"run": a, "jobs": rows}, nil); err != nil {
			return FlakeJob{}, err
		}
	}
	if !logs {
		return result, nil
	}
	dir := actionLogDirectory(result.Job)
	for _, row := range rows {
		m := value.Obj(row)
		if !value.Equal(m["id"], jobID) && actionLogDirectory(value.String(m["name"])) == dir {
			return FlakeJob{}, errors.New("ambiguous attempt log job directory")
		}
	}
	data, large, err := resources.CIResource(ctx, base+"/logs", maxFlakeLogArchive)
	if err != nil || large {
		return FlakeJob{}, errors.Join(err, errors.New("attempt log unavailable or exceeds archive bound"))
	}
	if save != nil {
		if len(data) > maxFlakeLogArchive {
			return FlakeJob{}, errors.New("attempt log exceeds archive bound")
		}
		if err := save(nil, data); err != nil {
			return FlakeJob{}, err
		}
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return FlakeJob{}, errors.New("invalid attempt log archive")
	}
	seen = map[int]bool{}
	failed := 0
	for _, raw := range value.List(job["steps"]) {
		step := value.Obj(raw)
		number, conclusion := value.Int(step["number"]), value.String(step["conclusion"])
		if number <= 0 || seen[number] || step["status"] != "completed" ||
			(conclusion != "success" && conclusion != "failure" && conclusion != "skipped") {
			return FlakeJob{}, errors.New("ambiguous, incomplete, or unsupported attempt step")
		}
		seen[number] = true
		if result.Conclusion == "failure" && conclusion != "failure" || conclusion == "skipped" {
			continue
		}
		if conclusion == "failure" {
			failed++
		}
		prefix := fmt.Sprintf("%s/%d_", dir, number)
		var member *zip.File
		for _, entry := range archive.File {
			if !strings.HasPrefix(entry.Name, prefix) || path.Dir(entry.Name) != dir || !strings.HasSuffix(entry.Name, ".txt") {
				continue
			}
			if member != nil {
				return FlakeJob{}, errors.New("ambiguous attempt step log")
			}
			member = entry
		}
		if member == nil {
			if conclusion == "failure" {
				return FlakeJob{}, errors.New("failed attempt step log unavailable")
			}
			continue
		}
		log, err := flakeStepLog(member)
		if err != nil {
			if conclusion == "failure" {
				return FlakeJob{}, err
			}
			continue
		}
		result.Steps = append(result.Steps, FlakeStep{ArchiveMember: member.Name, Name: value.String(step["name"]), Number: number, Conclusion: conclusion, Log: log})
	}
	if len(result.Steps) == 0 || result.Conclusion == "failure" && failed == 0 {
		return FlakeJob{}, errors.New("attempt job has no complete relevant steps")
	}
	return result, nil
}

func actionLogDirectory(name string) string {
	return strings.NewReplacer("<", "_", ">", "_", ":", "_", "\"", "_", "/", "_", "\\", "_", "|", "_", "?", "_", "*", "_").Replace(name)
}

func flakeStepLog(member *zip.File) ([]byte, error) {
	if member.UncompressedSize64 > maxFlakeStepLog {
		return nil, errors.New("attempt step log exceeds bound")
	}
	stream, err := member.Open()
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, maxFlakeStepLog+1))
	if err != nil || len(data) == 0 || len(data) > maxFlakeStepLog {
		return nil, errors.Join(err, errors.New("attempt step log unavailable or exceeds bound"))
	}
	return data, nil
}
