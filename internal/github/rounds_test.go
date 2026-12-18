package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRoundSnapshotRequiresCurrentWorkflowAttemptJobs(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"success", "rerun-queued", "old-job", "missing-job", "unavailable", "movement", "wrong-head", "missing-protected", "wrong-app"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			p := Pull{Repository: "o/r", URL: "https://github.com/o/r/pull/1", Head: strings.Repeat("a", 40), BaseRef: "main"}
			reads := 0
			api := apiFunc(func(_ context.Context, method, path string, body value.Map) (any, error) {
				if method == "POST" && path == "graphql" && strings.Contains(value.String(body["query"]), "requiredStatusChecks") {
					var protection any
					if scenario == "missing-protected" {
						protection = value.Map{"requiresStatusChecks": true, "requiredStatusChecks": []any{value.Map{"context": "missing", "app": nil}}}
					}
					return value.Map{"data": value.Map{"repository": value.Map{"ref": value.Map{"name": "main", "branchProtectionRule": protection}}}}, nil
				}
				if method != "GET" {
					t.Fatalf("unexpected mutation %s", method)
				}
				switch {
				case strings.Contains(path, "/rules/branches/main?"):
					if scenario == "wrong-app" {
						return []any{value.Map{"type": "required_status_checks", "parameters": value.Map{"required_status_checks": []any{value.Map{"context": "test", "integration_id": 999}}}}}, nil
					}
					return []any{}, nil
				case strings.Contains(path, "/check-runs?"):
					checks := []any{value.Map{"id": 101, "head_sha": p.Head, "name": "test", "status": "completed", "conclusion": "success", "app": value.Map{"slug": "github-actions"}}}
					return value.Map{"total_count": len(checks), "check_runs": checks}, nil
				case strings.Contains(path, "/status?"):
					return value.Map{"total_count": 0, "statuses": []any{}}, nil
				case strings.Contains(path, "/actions/runs?"):
					reads++
					run := value.Map{"id": 11, "workflow_id": 7, "run_attempt": 2, "head_sha": p.Head, "status": "completed", "conclusion": "success"}
					if scenario == "rerun-queued" || scenario == "movement" && reads == 2 {
						run["status"], run["conclusion"] = "queued", nil
					}
					if scenario == "wrong-head" {
						run["head_sha"] = strings.Repeat("b", 40)
					}
					return value.Map{"total_count": 1, "workflow_runs": []any{run}}, nil
				case strings.Contains(path, "/attempts/2/jobs?"):
					if scenario == "unavailable" {
						return nil, errors.New("job evidence unavailable")
					}
					if scenario == "missing-job" {
						return value.Map{"total_count": 0, "jobs": []any{}}, nil
					}
					id := 101
					if scenario == "old-job" {
						id = 102
					}
					return value.Map{"total_count": 1, "jobs": []any{value.Map{"id": 31, "run_id": 11, "run_attempt": 2, "name": "test", "status": "completed", "conclusion": "success", "check_run_url": fmt.Sprintf("https://api.github.com/repos/o/r/check-runs/%d", id)}}}, nil
				default:
					return nil, fmt.Errorf("unexpected path %s", path)
				}
			})
			snapshot, err := RoundSnapshot(context.Background(), api, p)
			if scenario == "unavailable" || scenario == "wrong-head" {
				if err == nil {
					t.Fatal("unavailable/stale provenance accepted", snapshot)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "success" || scenario == "missing-protected" || scenario == "wrong-app" {
				check := value.Obj(value.List(snapshot["checks"])[0])
				if snapshot["result"] != "success" || value.Int(check["run_id"]) != 11 || value.Int(check["attempt"]) != 2 || value.Int(check["job_id"]) != 31 {
					t.Fatal(snapshot)
				}
				if scenario != "success" && len(value.List(snapshot["required_checks"])) != 1 {
					t.Fatal("required policy was dropped", snapshot)
				}
			} else if snapshot["result"] != "pending" {
				t.Fatal("old/moving attempts established completion", snapshot)
			}
		})
	}
}
