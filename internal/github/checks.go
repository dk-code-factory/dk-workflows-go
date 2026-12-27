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
	for _, raw := range runs {
		r := value.Obj(raw)
		id := value.Int(r["id"])
		key := fmt.Sprintf("check:%d", id)
		if id <= 0 || seen[key] || r["head_sha"] != p.Head || !value.Text(r["name"]) {
			return nil, errors.New("ambiguous or stale check-run identity")
		}
		seen[key] = true
		bucket, err := checkRunBucket(r)
		if err != nil {
			return nil, err
		}
		checks = append(checks, value.Map{"name": r["name"], "workflow": nil, "link": r["html_url"], "startedAt": r["started_at"], "bucket": bucket, "check_run_id": id, "status": r["status"], "conclusion": r["conclusion"], "app": value.Obj(r["app"])["slug"], "app_id": value.Obj(r["app"])["id"]})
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
		checks = append(checks, value.Map{"name": name, "workflow": nil, "link": r["target_url"], "startedAt": r["created_at"], "bucket": bucket, "status_id": r["id"], "state": r["state"]})
	}
	result := checkResult(checks)
	return value.Map{"url": p.URL, "head": p.Head, "result": result, "raw_result": result, "checks": checks}, nil
}

func checkRunBucket(run value.Map) (string, error) {
	if run["status"] != "completed" {
		return "pending", nil
	}
	switch run["conclusion"] {
	case "success":
		return "pass", nil
	case "neutral", "skipped":
		return "skipping", nil
	case "failure", "timed_out", "action_required", "startup_failure":
		return "fail", nil
	case "cancelled", "stale":
		return "cancel", nil
	default:
		return "", errors.New("unsupported completed check-run conclusion")
	}
}

func checkResult(checks []any) string {
	if len(checks) == 0 {
		return "no_checks"
	}
	result := "success"
	for _, raw := range checks {
		switch value.Obj(raw)["bucket"] {
		case "fail", "cancel":
			result = "failure"
		case "pass", "skipping":
		default:
			return "pending"
		}
	}
	return result
}
