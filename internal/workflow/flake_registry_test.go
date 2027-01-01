package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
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

func TestDiscoveryListingEvidence(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	r := Runtime{Locations: loc, Directory: t.TempDir(), Repository: "github.com/o/r", Engine: &Engine{Config: config.Loader{Locations: loc}}}
	targets := []value.Map{}
	for _, name := range []string{"a.yml", "b.yml", "c.yml"} {
		targets = append(targets, value.Map{"workflow": ".github/workflows/" + name, "job": "unit", "test": "TestRetry", "signature": "timeout"})
	}
	now := time.Now().UTC().Format(time.RFC3339)
	head := strings.Repeat("a", 40)
	var queries []string
	archive := makeFlakeArchive(t, "unit", "TestRetry", "timeout", "fail")
	responses := map[string]any{}
	for i, id := range []string{"1", "2"} {
		run, jobs := flakeAttemptResponses(i+1, 1, 10+i, head, value.String(targets[i]["workflow"]), "unit", "failure", now)
		run["created_at"] = now
		base := "repos/o/r/actions/runs/" + id + "/attempts/1"
		responses[base], responses[base+"/jobs?per_page=100"] = run, jobs
	}
	r.API = repairEvidenceAPI{call: func(ctx context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			t.Fatal(method)
		}
		if strings.HasPrefix(path, "repos/o/r/issues?") {
			return []any{}, nil
		}
		if strings.HasPrefix(path, "repos/o/r/actions/workflows/") {
			queries = append(queries, path)
			id := "1"
			if strings.Contains(path, "b.yml") {
				id = "2"
			}
			return value.Map{"workflow_runs": []any{responses["repos/o/r/actions/runs/"+id+"/attempts/1"]}, "total_count": 1}, nil
		}
		if item, ok := responses[path]; ok {
			return item, nil
		}
		t.Fatal(path)
		return nil, nil
	}, read: func(context.Context, string, int) ([]byte, bool, error) { return archive, false, nil }}
	out, err := r.RegistryReport(t.Context(), "discover", value.Map{"max_runs": 2}, targets, false)
	if err != nil || len(queries) != 2 || !strings.Contains(queries[0], "a.yml") || !strings.Contains(queries[0], "per_page=2") || !strings.Contains(queries[1], "b.yml") || !strings.Contains(queries[1], "per_page=1") {
		t.Fatal(queries, err)
	}
	report, err := storage.Read(value.String(out["evidence_file"]))
	limits := value.Obj(report["limits"])
	files := value.List(report["evidence_files"])
	if err != nil || len(files) != 2 || value.Int(report["runs"]) != 2 || value.Int(limits["archive_bytes"]) != 1<<20 || value.Int(limits["report_bytes"]) != 128<<10 || !value.Equal(report["limits_reached"], []any{"runs"}) {
		t.Fatal(report, err)
	}
	issues, err := storage.Read(value.String(report["issues_file"]))
	if err != nil || issues["complete"] != true || !value.Equal(issues["open_issues"], []any{}) {
		t.Fatal(issues, err)
	}
	for i, raw := range files {
		history, err := storage.Read(value.String(raw))
		if err != nil {
			t.Fatal(err)
		}
		listing, err := storage.Read(value.String(history["runs_file"]))
		rows := value.List(listing["workflow_runs"])
		if err != nil || len(rows) != 1 || value.Int(value.Obj(rows[0])["id"]) != i+1 || value.Obj(rows[0])["path"] != targets[i]["workflow"] {
			t.Fatal(listing, err)
		}
	}
}

func TestManagedFlakeRegistry(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	const repo = "github.com/o/r"
	r := Runtime{Locations: loc, Directory: t.TempDir(), Repository: repo, Engine: &Engine{Repository: repo, Config: config.Loader{Locations: loc}}}
	r.Bind()
	reg, err := ci.OpenRegistry(loc, r.Directory, repo)
	if err != nil {
		t.Fatal(err)
	}
	failure := value.Map{"repo": repo, "head": strings.Repeat("a", 40), "workflow": knownFlakeWorkflow, "job": "unit", "test": "First", "signature": "timeout", "run_id": 1, "attempt": 1, "job_id": 2, "url": "https://github.com/o/r/actions/runs/1/job/2", "completed_at": "2026-01-01T00:00:00Z", "outcome": "fail", "complete": true}
	if err := reg.Save(t.Context(), []any{failure, value.Merge(failure, value.Map{"test": "Second"})}); err != nil {
		t.Fatal(err)
	}
	target := value.Map{"workflow": knownFlakeWorkflow, "job": "unit", "test": "First", "signature": "timeout"}
	issue := value.Map{"number": 42, "state": "open", "html_url": "https://github.com/o/r/issues/42", "updated_at": "2026-01-01T00:00:00Z", "body": "Known flaky test: `" + knownFlakeWorkflow + "` `unit` `First` `timeout`"}
	reads := 0
	r.API = repairEvidenceAPI{call: func(_ context.Context, method, path string, _ value.Map) (any, error) {
		reads++
		if method != "GET" {
			t.Fatal(method)
		}
		if strings.HasPrefix(path, "repos/o/r/issues?") && strings.Contains(path, "per_page=3") {
			return []any{issue}, nil
		}
		if path == "repos/o/r/issues/42" {
			return issue, nil
		}
		t.Fatal(path)
		return nil, nil
	}}
	invoke := func(action string, extra value.Map) (value.Map, error) {
		req := Request{ID: "registry", Invocation: config.Invocation{Skill: ciFlakesSkill, Options: value.Map{"max_issues": 3}}, Inputs: value.Map{"flakes": value.Merge(value.Map{"mode": "registry", "action": action}, extra)}}
		out, err := r.Engine.Execute(t.Context(), req)
		if err == nil && (!out.Complete || out.Report["authority"] != false) {
			t.Fatal(out)
		}
		return value.Obj(out.Report["registry"]), err
	}
	for _, bad := range []value.Map{{"targets": []any{}}, {"limit": 101}, {"offset": 0.5}, {"history": true}, {"compact": "no"}, {"issues": []any{1}}, {"targets": []any{value.Map{"job": "unit"}}}} {
		if _, err := invoke("discover", bad); err == nil {
			t.Fatal(bad)
		}
	}
	for n, name := range []string{"First", "Second"} {
		page, err := invoke("status", value.Map{"limit": 1, "offset": n})
		entries := value.List(page["entries"])
		if err != nil || len(entries) != 1 || page["stored_only"] != true || value.Obj(entries[0])["test"] != name || reads != 0 {
			t.Fatal(page, err, reads)
		}
	}
	report, err := invoke("discover", value.Map{"targets": []any{target}})
	if err != nil || !value.Text(report["evidence_file"]) || value.Int(value.Obj(report["counts"])["active"]) != 1 {
		t.Fatal(report, err)
	}
	issue["state"] = "closed"
	for _, action := range []string{"show", "list", "sync"} {
		extra := value.Map{"compact": false}
		if action == "show" {
			extra["history"] = true
			extra["targets"] = []any{target}
		}
		before := reads
		page, err := invoke(action, extra)
		entries := value.List(page["entries"])
		if err != nil || len(entries) != 1 || value.Obj(entries[0])["status"] != "closed" || reads != before+1 {
			t.Fatal(page, err, reads)
		}
		if action == "show" {
			items := value.List(page["observations"])
			if len(items) != 1 || value.Obj(items[0])["test"] != "First" {
				t.Fatal(items)
			}
		}
	}
}
