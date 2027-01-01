package ci

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestClassificationDiagnostics(t *testing.T) {
	t.Parallel()
	reg, err := OpenRegistry(storage.Locations{Home: t.TempDir()}, t.TempDir(), "github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a", 40)
	snapshot := value.Map{"head": head, "result": "failure", "checks": []any{value.Map{"bucket": "fail", "link": "job-url"}}}
	report := value.Map{"complete": true, "tests": []any{value.Map{"test": "TestRace", "signature": "timeout", "outcome": "fail"}}}
	step := value.Map{"number": 1, "status": "completed", "conclusion": "failure", "report": report}
	check := value.Map{"link": "job-url", "run_id": 1, "attempt": 1, "job_id": 2, "workflow": ".github/workflows/ci.yml", "job": "test", "status": "completed", "conclusion": "failure", "steps": []any{step}}
	evidence := value.Map{"repo": reg.Repository, "head": head, "checks": []any{check}}
	searches := 0
	run := func(ctx context.Context) (value.Map, error) {
		api := registryReader(func(path string) (any, error) {
			if !strings.HasPrefix(path, "search/issues?") {
				t.Fatal(path)
			}
			searches++
			<-ctx.Done()
			return nil, ctx.Err()
		})
		return reg.ClassifyPR(ctx, api, snapshot, evidence, value.Map{"max_issues": 5}, nil, nil)
	}
	first, err := ClassifyTerminal(WithoutDiscovery(t.Context()), time.Minute, nil, snapshot, run)
	if err != nil || searches != 0 || first["result"] != "failure" || first["discovery"] != nil || value.Obj(first["classification"])["timed_out"] != false {
		t.Fatal(first, err, searches)
	}
	data, err := reg.Load()
	if err != nil || len(value.Obj(data["scans"])) != 0 {
		t.Fatal(data, err)
	}
	got, err := ClassifyTerminal(t.Context(), time.Second, nil, snapshot, run)
	info := value.Obj(got["classification"])
	blockers := value.List(got["blockers"])
	if !errors.Is(err, context.DeadlineExceeded) || searches != 1 || got["result"] != "failure" || got["raw_result"] != "failure" || got["head"] != head || info["timed_out"] != true || !value.Text(info["next_action"]) || info["phase"] != "search named failures" || value.Obj(got["discovery"])["status"] != "timed_out" || len(blockers) != 2 || value.Obj(blockers[0])["code"] != "unverified_named_test" {
		t.Fatal(got, err, searches)
	}
	for _, field := range []string{"targets_file", "evidence_file"} {
		saved, err := storage.Read(value.String(got[field]))
		if err != nil || saved["head"] != head {
			t.Fatal(field, saved, err)
		}
	}
	got, err = ClassifyTerminal(t.Context(), 10*time.Millisecond, nil, snapshot, func(ctx context.Context) (value.Map, error) {
		<-ctx.Done()
		return value.Map{"result": "known_flakes", "flake_rerun_proof": "late"}, nil
	})
	if !errors.Is(err, context.DeadlineExceeded) || got["flake_rerun_proof"] != nil || got["result"] != "failure" || len(value.List(got["ignored_failures"])) != 0 {
		t.Fatal(got, err)
	}
}

func TestIssueTimeoutDiagnostics(t *testing.T) {
	t.Parallel()
	reg, err := OpenRegistry(storage.Locations{Home: t.TempDir()}, t.TempDir(), "github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := value.Map{"head": strings.Repeat("b", 40), "result": "failure"}
	calls := 0
	result, err := ClassifyTerminal(t.Context(), time.Minute, nil, snapshot, func(ctx context.Context) (value.Map, error) {
		call, cancel := context.WithCancel(ctx)
		defer cancel()
		return reg.Synchronize(call, registryReader(func(_ string) (any, error) {
			calls++
			if calls == 2 {
				cancel()
			}
			return nil, context.DeadlineExceeded
		}), []int{1, 2, 3}, nil)
	})
	if !errors.Is(err, context.Canceled) || calls != 2 || value.Obj(result["classification"])["timed_out"] != false || value.Obj(result["issue_errors"])["https://github.com/o/r/issues/1"] != "issue request timed out" {
		t.Fatal(result, err, calls)
	}
	result, err = ClassifyTerminal(t.Context(), time.Minute, nil, snapshot, func(context.Context) (value.Map, error) { return nil, context.DeadlineExceeded })
	if !errors.Is(err, context.DeadlineExceeded) || value.Obj(result["classification"])["timed_out"] != false || result["result"] != "failure" {
		t.Fatal(result, err)
	}
}
