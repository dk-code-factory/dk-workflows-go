package github

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestForkGateIdentityAndEmptyAssociation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"changed-base", "same-id", "changed-id", "associated", "empty", "ambiguous", "missing", "wrong-fork", "wrong-branch", "old-attempt", "jobs", "deployment", "missing-deployments", "other-head", "push"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			p := Pull{Host: "github.com", Repository: "o/r", URL: "https://github.com/o/r/pull/1", Number: 1, Base: strings.Repeat("b", 40), HeadRepositoryID: 2, BaseRepositoryID: 1, Head: strings.Repeat("a", 40), HeadRef: "topic", HeadRepository: "guest/r", BaseRef: "main"}
			fork, base := value.Map{"id": 2, "full_name": "guest/r"}, value.Map{"id": 1, "full_name": "o/r"}
			pr := value.Map{"number": 1, "html_url": p.URL, "head": value.Map{"sha": p.Head, "ref": "topic", "repo": fork}, "base": value.Map{"sha": p.Base, "ref": "main", "repo": base}}
			run := value.Map{"id": 42, "run_attempt": 1, "head_sha": p.Head, "head_branch": "topic", "event": "pull_request", "repository": base, "head_repository": fork, "status": "completed", "conclusion": "action_required", "pull_requests": []any{pr}}
			switch mode {
			case "changed-base":
				value.Obj(pr["base"])["sha"] = strings.Repeat("d", 40)
			case "same-id":
				fork["id"] = 1
			case "changed-id":
				fork["id"] = 3
			case "empty", "ambiguous", "missing":
				run["pull_requests"] = []any{}
			case "wrong-fork":
				run["head_repository"] = value.Map{"id": 3, "full_name": "attacker/r"}
			case "wrong-branch":
				run["head_branch"] = "unreviewed"
			case "other-head":
				run["head_sha"] = strings.Repeat("c", 40)
			case "push":
				run["event"] = "push"
			}
			fallback := 0
			api := apiFunc(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" {
					t.Fatal("discovery mutated", method, path)
				}
				switch {
				case strings.Contains(path, "actions/runs?"):
					return value.Map{"total_count": 1, "workflow_runs": []any{run}}, nil
				case path == "repos/o/r/actions/runs/42":
					fresh := value.Clone(run).(value.Map)
					if mode == "old-attempt" {
						fresh["run_attempt"] = 2
					}
					return fresh, nil
				case strings.HasPrefix(path, "repos/o/r/pulls?state=open&head=guest%3Atopic"):
					fallback++
					if mode == "ambiguous" {
						return []any{pr, pr}, nil
					}
					if mode == "missing" {
						return []any{}, nil
					}
					return []any{pr}, nil
				case strings.Contains(path, "/attempts/1/jobs?"):
					jobs := []any{}
					if mode == "jobs" {
						jobs = append(jobs, value.Map{"id": 7})
					}
					return value.Map{"total_count": len(jobs), "jobs": jobs}, nil
				case strings.HasSuffix(path, "/pending_deployments"):
					if mode == "deployment" {
						return []any{value.Map{"id": 9}}, nil
					}
					if mode == "missing-deployments" {
						return nil, nil
					}
					return []any{}, nil
				}
				return nil, fmt.Errorf("unexpected %s", path)
			})
			gates, err := ForkGates(context.Background(), api, p)
			success := mode == "associated" || mode == "empty" || mode == "other-head" || mode == "push"
			if (err == nil) != success {
				t.Fatal(gates, err)
			}
			if mode == "empty" && (fallback != 1 || len(gates) != 1) {
				t.Fatal("empty association fallback failed", fallback, gates)
			}
			if (mode == "other-head" || mode == "push") && len(gates) != 0 {
				t.Fatal("approved unrelated run", gates)
			}
		})
	}
}

func TestForkGateUnfilteredPagination(t *testing.T) {
	t.Parallel()
	pages := 0
	api := apiFunc(func(_ context.Context, _, path string, _ value.Map) (any, error) {
		if !strings.HasPrefix(path, "repos/o/r/actions/runs?per_page=100&page=") {
			t.Fatal(path)
		}
		pages++
		count := 100
		if pages == 2 {
			count = 1
		}
		list := make([]any, count)
		for n := range list {
			list[n] = value.Map{"event": "push", "id": 100*pages + n}
		}
		return value.Map{"total_count": 101, "workflow_runs": list}, nil
	})
	gates, err := ForkGates(context.Background(), api, Pull{Repository: "o/r", HeadRepository: "guest/r"})
	if err != nil || len(gates) != 0 || pages != 2 {
		t.Fatal(gates, err, pages)
	}
}
