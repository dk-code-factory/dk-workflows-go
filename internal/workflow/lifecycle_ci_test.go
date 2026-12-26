package workflow

import (
	"encoding/json"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"path/filepath"
	"testing"
)

func TestContinuationKeepsIndependentBuildChecks(t *testing.T) {
	t.Parallel()
	e := Engine{Lifecycle: &tasks.Workflow{Root: t.TempDir()}}
	check := func(app, workflow, run int) value.Map {
		return value.Map{"name": "build", "bucket": "pass", "app_id": app, "workflow": workflow, "check_run_id": run}
	}
	out := func(checks ...any) Outcome {
		return Outcome{Complete: true, Report: value.Map{"ci": value.Map{"checks": checks, "result": "success"}}}
	}
	raw, err := json.Marshal(out(check(11, 1, 100), check(22, 1, 200)))
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Atomic(filepath.Join(e.Lifecycle.Root, "outcomes", "prior.json"), raw); err != nil {
		t.Fatal(err)
	}
	expected, err := e.priorCIChecks(value.Map{"state": "succeeded", "result": value.Map{"file": "prior.json", "hash": value.Hash(raw)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := requireCurrentCIChecks(out(check(22, 1, 200)), expected); err == nil {
		t.Fatal("missing app accepted")
	}
	if err := requireCurrentCIChecks(out(check(22, 1, 200), check(11, 2, 300)), expected); err == nil {
		t.Fatal("wrong workflow accepted")
	}
	if err := requireCurrentCIChecks(out(check(22, 1, 200), check(11, 1, 300)), expected); err != nil {
		t.Fatal(err)
	}
}
