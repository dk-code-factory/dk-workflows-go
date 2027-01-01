package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFlakeRegistryDiscovery(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	loc := storage.Locations{Home: t.TempDir()}
	r := Runtime{Locations: loc, Directory: t.TempDir(), Repository: "github.com/o/r", Engine: &Engine{Config: config.Loader{Locations: loc}}}
	now := time.Now().UTC().Format(time.RFC3339)
	run, jobs := flakeAttemptResponses(10, 1, 11, head, knownFlakeWorkflow, "test", "failure", now)
	run["created_at"] = now
	archive := makeFlakeArchive(t, "test", "TestIntermittent", knownFlakeOutput, "fail")
	target := value.Map{"workflow": knownFlakeWorkflow, "job": "test", "test": knownFlakeTest, "signature": value.MustDigest([]string{knownFlakeOutput})}
	body, _ := value.Canonical(value.Merge(target, value.Map{"flaky": true}))
	issue := value.Map{"number": 42, "html_url": "https://github.com/o/r/issues/42", "state": "open", "updated_at": now, "body": "\x60\x60\x60dk-flaky\n" + string(body) + "\n\x60\x60\x60"}
	inventoryFailed := false
	listings := 0
	r.API = repairEvidenceAPI{call: func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			t.Fatal(method)
		}
		switch {
		case strings.HasPrefix(path, "repos/o/r/issues?"):
			if inventoryFailed {
				return nil, errors.New("listing unavailable")
			}
			return []any{value.Map{"number": 41, "pull_request": value.Map{}}, issue}, nil
		case path == "repos/o/r/issues/42":
			return issue, nil
		case strings.HasPrefix(path, "repos/o/r/actions/workflows/test.yml/runs?"):
			listings++
			return value.Map{"workflow_runs": []any{run}, "total_count": 1}, nil
		case path == "repos/o/r/actions/runs/10/attempts/1":
			return run, nil
		case path == "repos/o/r/actions/runs/10/attempts/1/jobs?per_page=100":
			return jobs, nil
		}
		t.Fatal(path)
		return nil, nil
	}, read: func(context.Context, string, int) ([]byte, bool, error) { return archive, false, nil }}
	discover := func() value.Map {
		report, err := r.RegistryReport(t.Context(), "discover", nil, []value.Map{target}, false)
		if err != nil {
			t.Fatal(err)
		}
		entries := value.List(value.Obj(report["verification"])["entries"])
		if len(entries) != 1 || value.Obj(entries[0])["active"] != true {
			t.Fatal(report)
		}
		return report
	}
	discover()
	inventoryFailed = true
	if report := discover(); len(value.List(report["missing"])) != 1 || listings != 1 {
		t.Fatal(report, listings)
	}
	issue["state"] = "closed"
	report, err := r.RegistryReport(t.Context(), "show", nil, []value.Map{target}, true)
	if err != nil || len(value.List(report["observations"])) != 1 || value.Obj(value.List(report["entries"])[0])["status"] != "closed" {
		t.Fatal(report, err)
	}
}
