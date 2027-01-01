package ci

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPRDiscoveryLimits(t *testing.T) {
	t.Parallel()
	reg := Registry{Repository: "github.com/o/r"}
	targets := []value.Map{{"test": "C"}, {"test": "B"}, {"test": "A"}, {"test": "A"}}
	queries := []string{}
	api := registryReader(func(path string) (any, error) {
		u, err := url.Parse(path)
		if err != nil || u.Path != "search/issues" {
			t.Fatal(path, err)
		}
		queries = append(queries, u.Query().Get("q"))
		return value.Map{"total_count": 0, "items": []any{}}, nil
	})
	report := value.Map{}
	found, err := reg.searchTests(t.Context(), api, targets, 2, report)
	if err != nil || len(found) != 0 || !value.Equal(report["limits_reached"], []any{"open_issues"}) || report["queries"] != 2 || len(queries) != 2 || !strings.Contains(queries[0], "\"A\"") || !strings.Contains(queries[1], "\"B\"") {
		t.Fatal(queries, found, err)
	}
	calls := 0
	api = registryReader(func(path string) (any, error) {
		calls++
		return value.Map{"items": []any{value.Map{"number": 1, "html_url": "https://github.com/o/r/issues/1", "state": "open"}}, "total_count": 100}, nil
	})
	found, err = reg.searchTests(t.Context(), api, targets, 1, report)
	if err != nil || len(found) != 1 || calls != 1 {
		t.Fatal(found, calls, err)
	}
	entry := value.Map{"test": "A", "status": "active", "issue_url": "https://github.com/o/r/issues/1", "history": []any{"private"}}
	report = value.Map{"verification": value.Map{"entries": []any{entry}, "issue_errors": value.Map{"1": "a", "2": "b"}, "unavailable_issues": []any{1, 2}}, "missing": []any{1, 2}, "targets": []any{entry}, "unlinked_candidates": []any{targets[0], targets[0]}}
	page, err := CompactFlakes(report, 0, 1)
	if err != nil || page["total"] != 2 || page["next_offset"] != 1 || page["unlinked_candidates"] != 1 || page["missing_count"] != 2 || page["unavailable_issue_count"] != 2 || page["issue_error_count"] != 2 || len(value.Obj(page["issue_errors"])) != 1 || value.Obj(page["counts"])["active"] != 1 || value.Obj(value.List(page["entries"])[0])["history"] != nil {
		t.Fatal(page, err)
	}
}

func TestPRDiscoveryClaims(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"legacy", "empty", "unavailable", "limited", "contended"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			reg, err := OpenRegistry(storage.Locations{Home: t.TempDir()}, t.TempDir(), "github.com/o/r")
			if err != nil {
				t.Fatal(err)
			}
			head := strings.Repeat("c", 40)
			snapshot := value.Map{"head": head, "result": "failure", "checks": []any{value.Map{"bucket": "fail", "link": "job"}}}
			report := value.Map{"complete": true, "tests": []any{value.Map{"test": "First", "signature": "timeout", "outcome": "fail"}, value.Map{"test": "Second", "signature": "other", "outcome": "fail"}}}
			step := value.Map{"number": 1, "status": "completed", "conclusion": "failure", "report": report}
			job := value.Map{"link": "job", "run_id": 1, "attempt": 1, "job_id": 2, "workflow": "ci.yml", "job": "test", "status": "completed", "conclusion": "failure", "steps": []any{step}}
			evidence := value.Map{"repo": reg.Repository, "head": head, "checks": []any{job}}
			opts := value.Map{"lookback_days": 10, "max_runs": 20, "max_issues": 5}
			if scenario == "limited" {
				opts["max_issues"] = 1
			}
			key, err := failureKey(ctx, evidence)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "legacy" {
				old := registryDigest(value.Map{"failure": key, "discovery_options": opts})
				if err := reg.update(ctx, func(data value.Map) error { value.Obj(data["scans"])[old] = value.Map{"status": "running"}; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			var release func()
			calls := 0
			api := registryReader(func(path string) (any, error) {
				calls++
				if scenario == "contended" || scenario == "unavailable" {
					if scenario == "contended" {
						unlock, err := storage.Lock(ctx, reg.Path+".lock")
						if err != nil {
							t.Fatal(err)
						}
						release = unlock
					}
					return nil, errors.New("lookup unavailable")
				}
				return value.Map{"items": []any{}, "total_count": 0}, nil
			})
			classify := func() value.Map {
				d, err := reg.ClassifyPR(ctx, api, snapshot, evidence, opts, nil, nil)
				if err != nil || d["result"] != "failure" {
					t.Fatal(d, err)
				}
				return value.Obj(d["discovery"])
			}
			claim := classify()
			if release != nil {
				release()
			}
			if scenario == "legacy" {
				if calls != 0 || claim != nil {
					t.Fatal(calls, claim)
				}
				return
			}
			if !value.Text(claim["fingerprint"]) || claim["target_count"] != 2 || claim["queries"] != calls || claim["open_issues"] != 0 {
				t.Fatal(claim, calls)
			}
			if scenario == "contended" {
				if claim["registry_status"] != "pending" || !value.Text(claim["finalization_error"]) {
					t.Fatal(claim)
				}
			} else if claim["registry_status"] != "recorded" {
				t.Fatal(claim)
			}
			if scenario == "unavailable" || scenario == "contended" {
				if claim["status"] != "failed" || len(value.List(claim["missing"])) != 1 {
					t.Fatal(claim)
				}
			} else if claim["status"] != "completed" || len(value.List(claim["missing"])) != 0 {
				t.Fatal(claim)
			}
			if (scenario == "limited") != (len(value.List(claim["limits_reached"])) == 1) {
				t.Fatal(claim)
			}
			saved, err := storage.Read(value.String(claim["evidence_file"]))
			if err != nil || !value.Equal(saved["open_issues"], []any{}) {
				t.Fatal(saved, err)
			}
			previous := calls
			job["attempt"] = 2
			if classify() != nil || previous != calls {
				t.Fatal("repeated a claimed search", calls)
			}
		})
	}
}
