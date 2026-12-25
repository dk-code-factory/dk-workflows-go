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
	for _, scenario := range []string{"success", "duplicate-reread", "rerun-queued", "old-job", "missing-job", "unavailable", "movement", "wrong-head", "missing-protected", "wrong-app", "missing-app", "missing-app-id"} {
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
					checks := []any{value.Map{"id": 101, "head_sha": p.Head, "name": "test", "status": "completed", "conclusion": "success", "app": value.Map{"slug": "github-actions", "id": 7}}}
					if scenario == "duplicate-reread" {
						checks = append(checks, value.Merge(value.Obj(checks[0]), value.Map{"id": 102, "name": "second"}))
					}
					if scenario == "missing-app" {
						delete(value.Obj(checks[0]), "app")
					} else if scenario == "missing-app-id" {
						delete(value.Obj(value.Obj(checks[0])["app"]), "id")
					}
					return value.Map{"total_count": len(checks), "check_runs": checks}, nil
				case strings.Contains(path, "/status?"):
					return value.Map{"total_count": 0, "statuses": []any{}}, nil
				case strings.Contains(path, "/actions/runs?"):
					reads++
					run := value.Map{"id": 11, "workflow_id": 7, "run_attempt": 2, "head_sha": p.Head, "status": "completed", "conclusion": "success"}
					if scenario == "rerun-queued" || scenario == "movement" && reads == 2 {
						run["status"], run["conclusion"] = "queued", nil
					}
					if scenario == "duplicate-reread" {
						other := run
						if reads == 1 {
							other = value.Merge(run, value.Map{"id": 12, "workflow_id": 8})
						}
						return value.Map{"total_count": 2, "workflow_runs": []any{run, other}}, nil
					}
					if scenario == "wrong-head" {
						run["head_sha"] = strings.Repeat("b", 40)
					}
					return value.Map{"total_count": 1, "workflow_runs": []any{run}}, nil
				case strings.Contains(path, "/runs/12/jobs?"):
					return value.Map{"total_count": 1, "jobs": []any{value.Map{"id": 32, "run_id": 12, "run_attempt": 2, "head_sha": p.Head, "name": "second", "status": "completed", "conclusion": "success", "check_run_url": "https://api.github.com/repos/o/r/check-runs/102"}}}, nil
				case strings.Contains(path, "/runs/11/jobs?"):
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
					return value.Map{"total_count": 1, "jobs": []any{value.Map{"id": 31, "run_id": 11, "run_attempt": 2, "head_sha": p.Head, "name": "test", "status": "completed", "conclusion": "success", "check_run_url": fmt.Sprintf("https://api.github.com/repos/o/r/check-runs/%d", id)}}}, nil
				default:
					return nil, fmt.Errorf("unexpected path %s", path)
				}
			})
			snapshot, err := RoundSnapshot(context.Background(), api, p)
			if scenario == "unavailable" || scenario == "wrong-head" || scenario == "missing-app" || scenario == "missing-app-id" {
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

func TestRoundSnapshotPartialRerunKeepsSuccessfulSibling(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"pending", "terminal", "inherited-check-omitted", "skipped", "neutral", "failure", "cancelled", "inherited-app-id-missing", "inherited-app-id-zero"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			p := Pull{Repository: "o/r", URL: "https://github.com/o/r/pull/1", Head: strings.Repeat("a", 40), BaseRef: "main"}
			check := func(id int, name, status, conclusion string) value.Map {
				return value.Map{"id": id, "head_sha": p.Head, "name": name, "status": status, "conclusion": conclusion, "app": value.Map{"slug": "github-actions", "id": 7}}
			}
			inheritedConclusion, inheritedBucket := "success", "pass"
			switch scenario {
			case "skipped", "neutral":
				inheritedConclusion, inheritedBucket = scenario, "skipping"
			case "failure":
				inheritedConclusion, inheritedBucket = scenario, "fail"
			case "cancelled":
				inheritedConclusion, inheritedBucket = scenario, "cancel"
			}
			status, conclusion := "completed", "success"
			if scenario == "pending" {
				status, conclusion = "in_progress", ""
			}
			job := func(id, attempt int, name, status, conclusion string) value.Map {
				return value.Map{"id": id, "run_id": 11, "run_attempt": attempt, "head_sha": p.Head, "name": name, "status": status, "conclusion": conclusion, "check_run_url": fmt.Sprintf("https://api.github.com/repos/o/r/check-runs/%d", id)}
			}
			api := apiFunc(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				switch {
				case method == "POST" && path == "graphql":
					return value.Map{"data": value.Map{"repository": value.Map{"ref": value.Map{"name": "main", "branchProtectionRule": nil}}}}, nil
				case strings.Contains(path, "/rules/branches/main?"):
					return []any{}, nil
				case strings.Contains(path, "/check-runs?"):
					checks := []any{check(202, "rerun", status, conclusion)}
					if scenario == "pending" || scenario == "terminal" {
						checks = append(checks, check(101, "unchanged", "completed", "success"))
					}
					return value.Map{"total_count": len(checks), "check_runs": checks}, nil
				case path == "repos/o/r/check-runs/101":
					inherited := check(101, "unchanged", "completed", inheritedConclusion)
					if scenario == "inherited-app-id-missing" {
						delete(value.Obj(inherited["app"]), "id")
					} else if scenario == "inherited-app-id-zero" {
						value.Obj(inherited["app"])["id"] = 0
					}
					return inherited, nil
				case strings.Contains(path, "/status?"):
					return value.Map{"total_count": 0, "statuses": []any{}}, nil
				case strings.Contains(path, "/actions/runs?"):
					return value.Map{"total_count": 1, "workflow_runs": []any{value.Map{"id": 11, "workflow_id": 7, "run_attempt": 2, "head_sha": p.Head, "status": status, "conclusion": conclusion}}}, nil
				case strings.Contains(path, "/runs/11/jobs?filter=all"):
					return value.Map{"total_count": 3, "jobs": []any{job(101, 1, "unchanged", "completed", inheritedConclusion), job(102, 1, "rerun", "completed", "failure"), job(202, 2, "rerun", status, conclusion)}}, nil
				default:
					return nil, fmt.Errorf("unexpected path %s", path)
				}
			})
			snapshot, err := RoundSnapshot(context.Background(), api, p)
			if scenario == "inherited-app-id-missing" || scenario == "inherited-app-id-zero" {
				if err == nil {
					t.Fatal("inherited check bypassed app provenance", snapshot)
				}
				return
			}
			want := "success"
			if scenario == "pending" {
				want = "pending"
			} else if inheritedBucket == "fail" || inheritedBucket == "cancel" {
				want = "failure"
			}
			if err != nil || snapshot["result"] != want || len(value.List(snapshot["checks"])) != 2 {
				t.Fatal("partial rerun lost inherited successful sibling", snapshot, err)
			}
			for _, raw := range value.List(snapshot["checks"]) {
				check := value.Obj(raw)
				if check["name"] == "unchanged" && (check["bucket"] != inheritedBucket || value.Int(check["attempt"]) != 2 || value.Int(check["job_attempt"]) != 1) {
					t.Fatal("inherited job manufactured current execution", check)
				}
			}
		})
	}
}

func TestRequiredCheckAppIdentity(t *testing.T) {
	t.Parallel()
	for _, id := range []any{nil, 7, 0, 1.5, "7", false, value.Map{}} {
		for _, graphPolicy := range []bool{true, false} {
			row := value.Map{"context": "test", "integration_id": id}
			var protection any
			var rules []any
			if graphPolicy {
				row["app"] = nil
				if id != nil {
					row["app"] = value.Map{"databaseId": id}
				}
				protection = value.Map{"requiresStatusChecks": true, "requiredStatusChecks": []any{row}}
				rules = []any{}
			} else {
				rules = []any{value.Map{"type": "required_status_checks", "parameters": value.Map{"required_status_checks": []any{row}}}}
			}
			api := apiFunc(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if path == "graphql" {
					return value.Map{"data": value.Map{"repository": value.Map{"ref": value.Map{"name": "main", "branchProtectionRule": protection}}}}, nil
				}
				return rules, nil
			})
			got, err := requiredChecks(context.Background(), api, Pull{Repository: "o/r", BaseRef: "main"})
			valid := id == nil || value.Equal(id, 7)
			if (err == nil) != valid || valid && (len(got) != 1 || value.Int(value.Obj(got[0])["app_id"]) != value.Int(id)) {
				t.Fatal(graphPolicy, id, got, err)
			}
		}
	}
}
