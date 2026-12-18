package github

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"os/exec"
	"strings"
)

// CIResourceAPI streams decoded job logs and artifact archives with a retained
// prefix bound. API.Call is JSON-only and must never decode these as JSON.
type CIResourceAPI interface {
	CIResource(context.Context, string, int) ([]byte, bool, error)
}

func (c CLI) CIResource(ctx context.Context, path string, limit int) ([]byte, bool, error) {
	if c.Host == "" || strings.ContainsAny(c.Host, "/\x00\r\n") || strings.ContainsAny(path, "\x00\r\n") || limit < 1 || limit > 1<<20 {
		return nil, false, errors.New("invalid bounded CI resource")
	}
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", c.Host, path)
	cmd.Dir = c.Directory
	out := &nativeAPIOutput{digest: sha256.New(), limit: limit}
	errout := &nativeAPIOutput{digest: sha256.New(), limit: 4096}
	cmd.Stdout, cmd.Stderr = out, errout
	err := cmd.Run()
	if err != nil {
		return nil, false, fmt.Errorf("CI resource unavailable: %w", err)
	}
	return out.prefix, out.count > int64(limit), nil
}

// FailureEvidence limits delivery to eight failed jobs, 16KB per log and 64KB
// overall. Truncated logs retain an explicit flag and exact remote reference.
// Unsupported external checks cannot be diagnosed from a name alone.
func FailureEvidence(ctx context.Context, api API, p Pull, snapshot value.Map) (value.Map, error) {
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
		logs, truncated, err := resource.CIResource(ctx, path+"/logs", limit)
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
		failures = append(failures, value.Map{"name": check["name"], "check": value.Clone(check), "failed_steps": steps, "log_ref": path + "/logs", "logs": strings.ToValidUTF8(string(logs), "\ufffd"), "truncated": truncated})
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
