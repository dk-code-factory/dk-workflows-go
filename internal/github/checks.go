package github

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CheckSnapshot reads both check runs and commit statuses for one immutable head.
func CheckSnapshot(ctx context.Context, api API, p Pull) (value.Map, error) {
	if len(p.Head) != 40 || strings.Trim(p.Head, "0123456789abcdef") != "" {
		return nil, errors.New("full pinned head SHA required")
	}
	base := fmt.Sprintf("repos/%s/commits/%s/", p.Repository, p.Head)
	runs, e := Pages(ctx, api, base+"check-runs?filter=latest", "check_runs")
	if e != nil {
		return nil, e
	}
	statuses, e := Pages(ctx, api, base+"status", "statuses")
	if e != nil {
		return nil, e
	}
	checks := []any{}
	seen := map[string]bool{}
	result := "success"
	add := func(m value.Map) {
		checks = append(checks, m)
		bucket := m["bucket"]
		if bucket == "fail" || bucket == "cancel" {
			result = "failure"
		} else if bucket != "pass" && bucket != "skipping" && result != "failure" {
			result = "pending"
		}
	}
	for _, raw := range runs {
		r := value.Obj(raw)
		id := value.Int(r["id"])
		key := fmt.Sprintf("check:%d", id)
		if id <= 0 || seen[key] || r["head_sha"] != p.Head || !value.Text(r["name"]) {
			return nil, errors.New("ambiguous or stale check-run identity")
		}
		seen[key] = true
		bucket := "pending"
		if r["status"] == "completed" {
			switch r["conclusion"] {
			case "success":
				bucket = "pass"
			case "neutral", "skipped":
				bucket = "skipping"
			case "failure", "timed_out", "action_required", "startup_failure":
				bucket = "fail"
			case "cancelled", "stale":
				bucket = "cancel"
			default:
				return nil, errors.New("unsupported completed check-run conclusion")
			}
		}
		add(value.Map{"name": r["name"], "workflow": nil, "link": r["html_url"], "startedAt": r["started_at"], "bucket": bucket, "check_run_id": id, "status": r["status"], "conclusion": r["conclusion"], "app": value.Obj(r["app"])["slug"], "app_id": value.Obj(r["app"])["id"]})
	}
	for _, raw := range statuses {
		r := value.Obj(raw)
		name := value.String(r["context"])
		if name == "" {
			return nil, errors.New("status context missing")
		}
		key := "status:" + name
		if seen[key] {
			return nil, errors.New("ambiguous repeated commit status context")
		}
		seen[key] = true
		bucket := "unsupported"
		switch r["state"] {
		case "success":
			bucket = "pass"
		case "failure", "error":
			bucket = "fail"
		case "pending":
			bucket = "pending"
		default:
			return nil, errors.New("unsupported commit status state")
		}
		add(value.Map{"name": name, "workflow": nil, "link": r["target_url"], "startedAt": r["created_at"], "bucket": bucket, "status_id": r["id"], "state": r["state"]})
	}
	if len(checks) == 0 {
		result = "no_checks"
	} else {
		for _, raw := range checks {
			if value.Obj(raw)["bucket"] == "pending" {
				result = "pending"
				break
			}
		}
	}
	return value.Map{"url": p.URL, "head": p.Head, "result": result, "raw_result": result, "checks": checks}, nil
}
