package ci

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type registryReader func(string) (any, error)

func (f registryReader) Call(_ context.Context, method, path string, _ value.Map) (any, error) {
	if method != "GET" {
		return nil, errors.New("unexpected mutation")
	}
	return f(path)
}

func TestRegistrySynchronization(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo = "github.com/o/r"
	registry, err := OpenRegistry(storage.Locations{Home: t.TempDir()}, t.TempDir(), "remote:GitHub.com/O/R")
	if err != nil {
		t.Fatal(err)
	}
	failure := value.Map{"repo": repo, "head": strings.Repeat("a", 40), "workflow": "ci.yml", "job": "unit", "test": "TestRetry", "signature": "timeout", "run_id": 11, "job_id": 12, "attempt": 1, "complete": true, "completed_at": "2026-01-01T00:00:00Z", "outcome": "fail", "url": "https://github.com/o/r/actions/runs/11/job/12"}
	pass := value.Merge(failure, value.Map{"outcome": "pass", "signature": "", "attempt": 2, "job_id": 13, "completed_at": "2026-01-01T00:01:00Z"})
	if err := registry.Save(ctx, []any{failure, value.Merge(pass, value.Map{"repo": "github.com/o/x"})}); err == nil {
		t.Fatal("accepted foreign evidence")
	}
	if err := registry.Save(ctx, []any{failure, failure}); err != nil {
		t.Fatal(err)
	}
	const quoted = "\x60ci.yml\x60 \x60unit\x60 \x60TestRetry\x60 \x60timeout\x60"
	issue := value.Map{"number": 2, "html_url": "https://github.com/o/r/issues/2", "title": "Possible failure", "body": quoted + "?", "state": "open", "updated_at": "2026-01-02T00:00:00Z"}
	offline := false
	reads := 0
	api := registryReader(func(path string) (any, error) {
		reads++
		if path != "repos/o/r/issues/2" {
			t.Fatal(path)
		}
		if offline {
			return nil, errors.New("failed")
		}
		return issue, nil
	})
	check := func(numbers []int, status string, history int) value.Map {
		t.Helper()
		report, err := registry.Synchronize(ctx, api, numbers, nil)
		if err != nil || len(value.List(report["entries"])) != 1 {
			t.Fatal(report, err)
		}
		row := value.Obj(value.List(report["entries"])[0])
		if row["status"] != status || row["active"] != (status == "active") || len(value.List(row["history"])) != history {
			t.Fatal(row)
		}
		return row
	}
	check([]int{2}, "candidate", 1)
	for _, change := range []value.Map{{"head": strings.Repeat("b", 40)}, {"complete": false}, {"attempt": 1, "job_id": 12}, {"completed_at": "2025-12-31T23:59:59Z"}, {"test": "other"}} {
		if err := registry.Save(ctx, []any{value.Merge(pass, change)}); err != nil {
			t.Fatal(err)
		}
	}
	check(nil, "candidate", 1)
	if err := registry.Save(ctx, []any{pass}); err != nil {
		t.Fatal(err)
	}
	row := check(nil, "active", 2)
	if value.Obj(row["proof"])["kind"] != "same_commit_fail_pass" {
		t.Fatal(row)
	}
	issue["state"] = "closed"
	check(nil, "closed", 3)
	offline = true
	check(nil, "unavailable", 4)
	check(nil, "unavailable", 4)
	offline = false
	issue["state"], issue["body"] = "open", "Confirmed flaky test. "+quoted
	row = check(nil, "active", 5)
	if value.Obj(row["proof"])["kind"] != "explicit_issue" {
		t.Fatal(row)
	}
	issue["body"] = "Not flaky. " + quoted
	check(nil, "candidate", 6)
	saved, err := registry.Load()
	if err != nil || len(value.List(saved["observations"])) != 7 || len(value.List(value.Obj(saved["issue_failures"])[value.String(issue["html_url"])])) != 1 {
		t.Fatal(saved, err)
	}
	count := reads
	if _, err := registry.Synchronize(ctx, api, nil, []value.Map{value.Merge(failure, value.Map{"signature": "other"})}); err != nil || reads != count {
		t.Fatal(reads, err)
	}
}

func TestRegistryIdentity(t *testing.T) {
	t.Parallel()
	item := value.Map{"workflow": "ci.yml", "job": "test", "test": "A:B", "signature": "timeout"}
	if got := registryDigest(identity(item)); got != value.Hash([]byte(`["ci.yml", "test", "A:B", "timeout"]`)) {
		t.Fatal(got)
	}
	for _, link := range []string{"https://github.com/o/x/issues/2", "https://github.com/o/r/issues/2?x", "https://github.com/o/r/issues/0", "http://github.com/o/r/issues/1"} {
		if _, err := issueNumber("github.com/o/r", link); err == nil {
			t.Fatal(link)
		}
	}
	if issueMatch(value.Map{"body": "A:B timeout"}, item) != "candidate" {
		t.Fatal("partial context treated as definitive")
	}
	body := "\x60\x60\x60dk-flaky\n" + `{"workflow":"ci.yml","test":"A:B","signature":"timeout","job":"test","flaky":true}` + "\n\x60\x60\x60"
	if issueMatch(value.Map{"body": body}, item) != "explicit" {
		t.Fatal("structured declaration missed")
	}
}

func TestRegistryRestart(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	const repo = "github.com/o/r"
	reg, err := OpenRegistry(loc, dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	original := value.Map{"entries": value.Map{}, "scans": value.Map{"existing": value.Map{"status": "completed"}}, "observations": []any{}, "attempt_evidence": value.Map{"original": "private"}}
	if err := storage.Write(reg.Path, original); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Synchronize(t.Context(), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRegistry(loc, dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := reopened.Load()
	if err != nil || !value.Equal(saved["scans"], original["scans"]) || !value.Equal(saved["attempt_evidence"], original["attempt_evidence"]) {
		t.Fatal(saved, err)
	}
	saved["entries"] = value.Map{"changed": value.Map{"issue_url": "https://github.com/o/r/issues/1"}}
	if err := storage.Write(reg.Path, saved); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Synchronize(t.Context(), nil, nil, nil); err == nil {
		t.Fatal("damaged registry accepted")
	}
	unchanged, err := storage.Read(reg.Path)
	if err != nil || !value.Equal(saved, unchanged) {
		t.Fatal("rewrote damaged registry", err)
	}
}
