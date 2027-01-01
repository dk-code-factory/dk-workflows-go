package github

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CIResourceAPI streams decoded job logs and artifact archives with a retained
// prefix bound. API.Call is JSON-only and must never decode these as JSON.
type CIResourceAPI interface {
	CIResource(context.Context, string, int) ([]byte, bool, error)
}

// CIJobLogTailAPI reads a bounded suffix of a named job log and describes the
// exact raw stream it was taken from. Other resources still use CIResource.
type CIJobLogTailAPI interface {
	CIJobLogTail(context.Context, string, int) (CIJobLogTail, error)
}

type CIJobLogTail struct {
	Bytes  []byte
	Total  int64
	SHA256 string
}

func (c CLI) CIResource(ctx context.Context, path string, limit int) ([]byte, bool, error) {
	type response struct {
		data      []byte
		truncated bool
	}
	result, err := retryRead(ctx, func(call context.Context) (response, error) {
		data, truncated, e := c.resourceAttempt(call, path, limit)
		return response{data, truncated}, e
	})
	return result.data, result.truncated, err
}
func (c CLI) resourceAttempt(ctx context.Context, path string, limit int) ([]byte, bool, error) {
	read, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &nativeAPIOutput{limit: limit, stop: cancel}
	err := c.readCIResource(read, path, limit, out)
	truncated := out.count > int64(limit)
	if err != nil {
		// Killing gh at the prefix bound is expected. Preserve caller
		// cancellation and ordinary nonzero exit statuses.
		var exit interface{ ExitCode() int }
		stopped := errors.Is(err, context.Canceled) || errors.As(err, &exit) && exit.ExitCode() == -1
		if !truncated || ctx.Err() != nil || !stopped {
			return nil, false, err
		}
	}
	return out.prefix, truncated, nil
}

func (c CLI) CIJobLogTail(ctx context.Context, path string, limit int) (CIJobLogTail, error) {
	if !strings.HasPrefix(path, "repos/") || !strings.Contains(path, "/actions/jobs/") || !strings.HasSuffix(path, "/logs") {
		return CIJobLogTail{}, errors.New("CI log tail requires a named job log")
	}
	return retryRead(ctx, func(ctx context.Context) (CIJobLogTail, error) {
		out := &ciLogTailOutput{nativeAPIOutput: nativeAPIOutput{digest: sha256.New()}, limit: limit}
		if err := c.readCIResource(ctx, path, limit, out); err != nil {
			return CIJobLogTail{}, err
		}
		return CIJobLogTail{Bytes: out.tail, Total: out.count, SHA256: hex.EncodeToString(out.digest.Sum(nil))}, nil
	})
}

type ciLogTailOutput struct {
	nativeAPIOutput
	tail  []byte
	limit int
}

func (out *ciLogTailOutput) Write(data []byte) (int, error) {
	_, _ = out.nativeAPIOutput.Write(data)
	if len(data) >= out.limit {
		out.tail = append(out.tail[:0], data[len(data)-out.limit:]...)
		return len(data), nil
	}
	if drop := len(out.tail) + len(data) - out.limit; drop > 0 {
		copy(out.tail, out.tail[drop:])
		out.tail = out.tail[:len(out.tail)-drop]
	}
	out.tail = append(out.tail, data...)
	return len(data), nil
}

func (c CLI) readCIResource(ctx context.Context, path string, limit int, out io.Writer) error {
	if c.Host == "" || strings.ContainsAny(c.Host, "/\x00\r\n") || strings.HasPrefix(path, "-") || strings.ContainsAny(path, "\x00\r\n") || limit < 1 || limit > 1<<20 {
		return errors.New("invalid bounded CI resource")
	}
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", c.Host, path)
	env, actor, authErr := c.appEnvironment(ctx, "GET", path)
	if actor != nil {
		authErr = errors.New("unsupported installation identity route")
	}
	if authErr != nil {
		return authErr
	}
	cmd.Env = env
	cmd.Dir = c.Directory
	stderr := &nativeAPIOutput{limit: nativeAPIDisplayBytes}
	cmd.Stderr = stderr
	cmd.Stdout = out
	err := cmd.Run()
	if err != nil {
		return fmt.Errorf("CI resource unavailable: %w", readFailure(err, stderr))
	}
	return nil
}

// FailureEvidence limits delivery to eight failed jobs, 16KB per log and 64KB
// overall. Truncated logs retain an explicit flag and exact remote reference.
// Unsupported external checks cannot be diagnosed from a name alone.
func FailureEvidence(ctx context.Context, api API, p Pull, snapshot value.Map) (value.Map, error) {
	return failureEvidence(ctx, api, p, snapshot, false)
}

// FailureEvidenceWithLogTails prefers the bounded terminal text for diagnosis.
// Existing clients without the tail capability retain the prefix behavior.
func FailureEvidenceWithLogTails(ctx context.Context, api API, p Pull, snapshot value.Map) (value.Map, error) {
	return failureEvidence(ctx, api, p, snapshot, true)
}

func failureEvidence(ctx context.Context, api API, p Pull, snapshot value.Map, preferTail bool) (value.Map, error) {
	resource, ok := api.(CIResourceAPI)
	if !ok {
		return nil, errors.New("bounded CI log/artifact capability unavailable")
	}
	failures := []any{}
	remaining := 64 << 10
	artifacts := []any{}
	seen := map[int]bool{}
	for _, raw := range value.List(snapshot["checks"]) {
		check := value.Obj(raw)
		if check["bucket"] != "fail" {
			continue
		}
		if len(failures) >= 8 || remaining <= 0 {
			return nil, errors.New("failed CI evidence exceeds bounded collection; narrow recovery required")
		}
		job, run, attempt := value.Int(check["job_id"]), value.Int(check["run_id"]), value.Int(check["attempt"])
		if job <= 0 || run <= 0 || attempt <= 0 || check["app"] != "github-actions" {
			return nil, errors.New("failed check has unavailable named job provenance")
		}
		path := fmt.Sprintf("repos/%s/actions/jobs/%d", p.Repository, job)
		result, err := api.Call(ctx, "GET", path, nil)
		if err != nil {
			return nil, err
		}
		detail := value.Obj(result)
		if !value.Equal(detail["id"], job) || detail["head_sha"] != p.Head || !value.Equal(detail["run_id"], run) || !value.Equal(detail["run_attempt"], check["job_attempt"]) || detail["name"] != check["name"] || detail["status"] != "completed" || detail["conclusion"] != check["conclusion"] {
			return nil, errors.New("CI failure job moved; refresh exact attempt")
		}
		limit := 16 << 10
		if remaining < limit {
			limit = remaining
		}
		var logs []byte
		var truncated bool
		var window value.Map
		if tails, ok := api.(CIJobLogTailAPI); preferTail && ok {
			tail, e := tails.CIJobLogTail(ctx, path+"/logs", limit)
			err = e
			if err == nil {
				start := tail.Total - int64(len(tail.Bytes))
				digest, digestErr := hex.DecodeString(tail.SHA256)
				if start < 0 || len(tail.Bytes) > limit || start > 0 && len(tail.Bytes) != limit ||
					digestErr != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != tail.SHA256 {
					return nil, errors.New("invalid bounded CI log tail provenance")
				}
				logs, truncated = tail.Bytes, start > 0
				window = value.Map{"start_byte": start, "total_bytes": tail.Total, "raw_sha256": tail.SHA256}
			}
		} else {
			logs, truncated, err = resource.CIResource(ctx, path+"/logs", limit)
		}
		if err != nil || len(logs) == 0 {
			return nil, errors.Join(err, errors.New("failed job logs unavailable; restore access before repair"))
		}
		remaining -= len(logs)
		steps := []any{}
		for _, step := range value.List(detail["steps"]) {
			s := value.Obj(step)
			if s["conclusion"] == "failure" {
				steps = append(steps, value.Map{"name": s["name"], "number": s["number"]})
			}
		}
		failure := value.Map{"name": check["name"], "check": value.Clone(check), "failed_steps": steps, "log_ref": path + "/logs", "logs": strings.ToValidUTF8(string(logs), "\ufffd"), "truncated": truncated}
		if window != nil {
			failure["log_window"] = window
		}
		failures = append(failures, failure)
		if !seen[run] {
			seen[run] = true
			listing, err := api.Call(ctx, "GET", fmt.Sprintf("repos/%s/actions/runs/%d/artifacts?per_page=16", p.Repository, run), nil)
			if err != nil {
				return nil, err
			}
			m := value.Obj(listing)
			rows, valid := m["artifacts"].([]any)
			if !valid || !value.Equal(m["total_count"], len(rows)) || len(rows) > 16 {
				return nil, errors.New("CI artifact inventory unavailable or exceeds bound")
			}
			for _, item := range rows {
				a := value.Obj(item)
				if value.Int(a["id"]) <= 0 || !value.Text(a["name"]) || value.Obj(a["workflow_run"])["head_sha"] != p.Head {
					return nil, errors.New("artifact source provenance unavailable")
				}
				artifacts = append(artifacts, value.Map{"id": a["id"], "name": a["name"], "expired": a["expired"], "size": a["size_in_bytes"], "run_id": run, "attempt": attempt, "head": p.Head, "ref": fmt.Sprintf("repos/%s/actions/artifacts/%d/zip", p.Repository, value.Int(a["id"]))})
			}
		}
	}
	if len(failures) == 0 {
		return nil, errors.New("no supported failed CI jobs")
	}
	return value.Map{"version": 1, "head": p.Head, "failures": failures, "artifacts": artifacts, "workflows": snapshot["workflows"]}, nil
}
