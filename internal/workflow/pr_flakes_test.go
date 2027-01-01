package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPRFlakes(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	loc := storage.Locations{Home: t.TempDir()}
	r := Runtime{Locations: loc, Engine: &Engine{Config: config.Loader{Locations: loc}}, Directory: t.TempDir(), Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/1"}
	const base = "repos/o/r/actions/runs/10"
	check := value.Map{"id": 101, "head_sha": head, "name": "unit", "status": "completed", "conclusion": "failure", "app": value.Map{"slug": "github-actions", "id": 1}, "html_url": "https://github.com/o/r/actions/runs/10/job/101"}
	run, jobs := flakeAttemptResponses(10, 1, 101, head, knownFlakeWorkflow, "unit", "failure", "2026-01-01T00:00:00Z")
	archive := makeFlakeArchive(t, "unit", "TestIntermittent", knownFlakeOutput, "fail")
	issue := value.Map{"number": 42, "state": "open", "updated_at": "2026-01-01T00:00:00Z", "html_url": "https://github.com/o/r/issues/42", "title": knownFlakeTest}
	searches, reads := 0, 0
	stale := false
	archives := 0
	r.API = repairEvidenceAPI{call: func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method != "GET" {
			t.Fatal(method)
		}
		switch {
		case path == "repos/o/r/pulls/1":
			return handlerPull(head), nil
		case path == "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case path == "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case strings.Contains(path, "/check-runs?"):
			return value.Map{"total_count": 1, "check_runs": []any{check}}, nil
		case strings.Contains(path, "/status?"):
			return value.Map{"total_count": 0, "statuses": []any{}}, nil
		case path == base || path == base+"/attempts/1" || path == base+"/attempts/2":
			return run, nil
		case path == base+"/attempts/1/jobs?per_page=100" || path == base+"/attempts/2/jobs?per_page=100":
			return jobs, nil
		case strings.HasPrefix(path, "search/issues?"):
			searches++
			if !strings.Contains(path, "%22fixture%3A%3ATestIntermittent%22") || !strings.Contains(path, "is%3Aopen") {
				t.Fatal(path)
			}
			return value.Map{"items": []any{issue}, "total_count": 1}, nil
		case path == "repos/o/r/issues/42":
			reads++
			if stale {
				run["run_attempt"] = 2
			}
			return issue, nil
		}
		t.Fatalf("unexpected read %s", path)
		return nil, nil
	}, read: func(_ context.Context, path string, _ int) ([]byte, bool, error) {
		if !strings.HasSuffix(path, "/logs") {
			t.Fatal(path)
		}
		archives++
		return archive, false, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pin, err := r.ObserveBoundary(ctx, "ci")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := github.CheckSnapshot(ctx, r.API, pin.Pull)
	if err != nil {
		t.Fatal(err)
	}
	classify := func() (value.Map, error) { return r.evidenceReader().learnPRFlakes(ctx, Request{}, pin, snapshot) }
	original := snapshot["checks"]
	snapshot["checks"] = append(value.List(original), value.Map{"link": "external", "bucket": "fail"})
	if _, err := classify(); err == nil || searches != 0 {
		t.Fatal("mixed failure searched or stale snapshot accepted", err, searches)
	}
	snapshot["checks"] = original
	registry, err := ci.OpenRegistry(loc, r.Directory, r.Repository)
	if err != nil {
		t.Fatal(err)
	}
	data, err := registry.Load()
	if err != nil || len(value.List(data["observations"])) != 1 {
		t.Fatal(data, err)
	}
	signature := value.Obj(value.List(data["observations"])[0])["signature"]
	issue["body"] = fmt.Sprintf("\x60%s\x60 \x60unit\x60 \x60%s\x60 \x60%s\x60", knownFlakeWorkflow, knownFlakeTest, signature)
	got, err := classify()
	if err != nil || got["result"] != "failure" || searches != 1 || reads != 1 || value.Obj(got["discovery"])["status"] != "completed" {
		t.Fatal(got, err, searches, reads)
	}
	run, jobs = flakeAttemptResponses(10, 2, 102, head, knownFlakeWorkflow, "unit", "success", "2026-01-01T00:01:00Z")
	check["id"], check["conclusion"], check["html_url"] = 102, "success", "https://github.com/o/r/actions/runs/10/job/102"
	archive = makeFlakeArchive(t, "unit", "TestIntermittent", "", "pass")
	green, err := github.CheckSnapshot(ctx, r.API, pin.Pull)
	if err != nil {
		t.Fatal(err)
	}
	start := archives
	for _, wantCached := range []bool{false, true} {
		learned, err := r.evidenceReader().learnPRFlakes(ctx, Request{}, pin, green)
		report := value.Obj(learned["learning"])
		attempts := value.List(report["attempts"])
		if err != nil || len(attempts) != 1 || len(value.List(report["missing"])) != 0 || archives != start+1 {
			t.Fatal(learned, err, archives)
		}
		item := value.Obj(attempts[0])
		if item["cached"] != wantCached || !value.Text(item["source_file"]) || !value.Text(item["source_digest"]) {
			t.Fatal(item)
		}
	}
	data, err = registry.Load()
	if err != nil || len(value.List(data["observations"])) != 2 {
		t.Fatal(data, err)
	}
	// Historical reports can contain setup logs and omit another required step.
	extra := value.Merge(value.Obj(value.List(data["observations"])[0]), value.Map{"step": 5, "test": "missing"})
	if err := registry.Save(ctx, []any{extra}); err != nil {
		t.Fatal(err)
	}
	learned, err := r.evidenceReader().learnPRFlakes(ctx, Request{}, pin, green)
	report := value.Obj(learned["learning"])
	missing := value.List(report["missing"])
	if err != nil || archives != start+2 || len(missing) != 1 || !value.Equal(value.Obj(missing[0])["steps"], []int{5}) {
		t.Fatal(learned, archives, err)
	}
	short, stop := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer stop()
	c, err := newFlakeCollector(r.API, r.Repository, flakeMaxJobReads)
	if err != nil {
		t.Fatal(err)
	}
	if result := r.optionalFollowups(short, c, registry, pin.Pull, green); len(value.List(result["missing"])) != 1 || archives != start+2 {
		t.Fatal(result)
	}
	run, jobs = flakeAttemptResponses(10, 1, 101, head, knownFlakeWorkflow, "unit", "failure", "2026-01-01T00:00:00Z")
	check["id"], check["conclusion"], check["html_url"] = 101, "failure", "https://github.com/o/r/actions/runs/10/job/101"
	archive = makeFlakeArchive(t, "unit", "TestIntermittent", knownFlakeOutput, "fail")
	got, err = classify()
	if err != nil || got["result"] != "known_flakes" || got["flake_rerun_proof"] != nil || searches != 1 {
		t.Fatal(got, err, searches)
	}
	issue["state"] = "closed"
	got, err = r.evidenceReader().learnPRFlakes(ci.WithoutDiscovery(ctx), Request{}, pin, snapshot)
	if err != nil || got["result"] != "failure" || searches != 1 || reads != 3 {
		t.Fatal(got, err, searches, reads)
	}
	stale = true
	if _, err := classify(); err == nil {
		t.Fatal("accepted changed attempt")
	}
}

func TestInterruptedPRClassification(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"second job", "download", "parse", "redirect"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			loc := storage.Locations{Home: t.TempDir()}
			r := Runtime{Locations: loc, Engine: &Engine{Config: config.Loader{Locations: loc}}, Directory: t.TempDir(), Repository: "github.com/o/r"}
			head := strings.Repeat("a", 40)
			pin := github.LifecyclePin{Pull: github.Pull{Head: head, HeadRepository: "o/r"}}
			first := value.Map{"link": "https://github.com/o/r/actions/runs/10/job/101", "name": "unit", "app": "github-actions", "status": "completed", "bucket": "fail", "conclusion": "failure"}
			second := value.Merge(first, value.Map{"link": "https://github.com/o/r/actions/runs/20/job/201"})
			snapshot := value.Map{"head": head, "result": "failure", "checks": []any{first, second}}
			run, jobs := flakeAttemptResponses(10, 1, 101, head, knownFlakeWorkflow, "unit", "failure", "2026-01-01T00:00:00Z")
			archive := makeFlakeArchive(t, "unit", "TestRetry", "timeout", "fail")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if phase == "redirect" {
				reg, err := ci.OpenRegistry(loc, r.Directory, r.Repository)
				if err != nil {
					t.Fatal(err)
				}
				dir := filepath.Dir(reg.Path)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(r.Directory, filepath.Join(dir, "flake-evidence")); err != nil {
					t.Fatal(err)
				}
			}
			const base = "repos/o/r/actions/runs/10"
			r.API = repairEvidenceAPI{call: func(ctx context.Context, method, path string, _ value.Map) (any, error) {
				switch path {
				case base, base + "/attempts/1":
					return run, nil
				case base + "/attempts/1/jobs?per_page=100":
					return jobs, nil
				case "repos/o/r/actions/runs/20":
					<-ctx.Done()
					return nil, ctx.Err()
				}
				t.Fatal(path)
				return nil, nil
			}, read: func(ctx context.Context, path string, _ int) ([]byte, bool, error) {
				if phase == "download" {
					cancel()
					return nil, false, ctx.Err()
				}
				return archive, false, nil
			}}
			progress := func(event value.Map) {
				if phase == "parse" && event["phase"] == "named test report" {
					cancel()
				}
			}
			got, err := ci.ClassifyTerminal(ctx, time.Second, progress, snapshot, func(call context.Context) (value.Map, error) {
				return r.evidenceReader().learnPRFlakes(call, Request{}, pin, snapshot)
			})
			if err == nil || got["result"] != "failure" || got["flake_rerun_proof"] != nil {
				t.Fatal(got, err)
			}
			if phase == "redirect" {
				files, e := os.ReadDir(r.Directory)
				if e != nil || len(files) != 0 || got["evidence_file"] != nil {
					t.Fatal(got, files, e)
				}
				return
			}
			if phase == "second job" && (!errors.Is(err, context.DeadlineExceeded) || value.Obj(got["classification"])["timed_out"] != true) {
				t.Fatal(got, err)
			}
			saved, err := storage.Read(value.String(got["evidence_file"]))
			rows := value.List(saved["checks"])
			if err != nil || saved["head"] != head || len(rows) == 0 || !value.Text(value.Obj(rows[len(rows)-1])["error"]) {
				t.Fatal(saved, got, err)
			}
			item := value.Obj(rows[0])
			if phase == "second job" && (len(rows) != 2 || value.Int(item["job_id"]) != 101 || value.Obj(rows[1])["link"] != second["link"]) {
				t.Fatal(saved)
			}
			metadata, err := storage.Read(value.String(item["source_file"]))
			if err != nil || value.Obj(metadata["run"])["head_sha"] != head || len(value.List(metadata["jobs"])) != 1 {
				t.Fatal(item, metadata, err)
			}
			if phase == "download" {
				if item["archive_file"] != nil {
					t.Fatal(item)
				}
				return
			}
			data, mode, err := storage.ReadRegular(value.String(item["archive_file"]), 1<<20)
			if err != nil || mode.Perm() != 0600 || value.Hash(data) != value.Hash(archive) {
				t.Fatal(item, mode, err)
			}
		})
	}
}
