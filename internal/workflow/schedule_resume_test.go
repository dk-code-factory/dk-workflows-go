package workflow

import (
	"context"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestManagedBoundaryResumeNewRunAndAssignmentChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	if err := storage.Atomic(filepath.Join(dir, "source.go"), []byte("package source\n")); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "https://github.com/o/r/pull/1", "")
	if err != nil {
		t.Fatal(err)
	}
	definition := LeafDefinition{Store: store, Directory: dir, ReadOnly: true}
	calls := 0
	worker := workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		calls++
		report := completionFixtureReport(value.Map{"complete": true, "findings": []any{}, "evidence": []any{}})
		original, _ := value.Canonical(report)
		return recordManagedFixture(t, store, r, Outcome{ID: r.ID, Complete: true, Evidence: "fixture-task", Original: original,
			Report:        report,
			NativeReceipt: value.Map{"taskId": "fixture-task", "text": string(original), "cost": value.Map{"status": "completed"}}}), nil
	})
	managed := ManagedWorker{Store: store, Worker: worker, Spec: definition.Spec, Start: tasks.StartOptions{Run: "run-1", Cycle: "cycle-1"}}
	request := Request{ID: "review/start/0", Role: "reviewer", ReviewerPhase: "start", Inputs: value.Map{"head": "old-head", "base": "old-base", "target": "old-target"}, Invocation: config.Invocation{Instructions: "Review architecture", Schedule: "both"}}
	first, err := managed.Execute(ctx, request)
	if err != nil || !first.Complete || !first.Historical {
		t.Fatal(first, err)
	}
	end := request
	end.ID, end.ReviewerPhase = "review/end/0", "end"
	if out, err := managed.Execute(ctx, end); err != nil || !out.Complete || calls != 2 {
		t.Fatal(out, err, calls)
	}
	// A new session sees edited source, changed predecessors and a later cycle.
	// Only the once-per-run obligation is reused; no current-head claim is made.
	if err := storage.Atomic(filepath.Join(dir, "source.go"), []byte("package source\n// edited\n")); err != nil {
		t.Fatal(err)
	}
	managed.Store = &tasks.Store{Root: store.Root, Subject: store.Subject}
	managed.Start.Cycle, managed.Start.Fresh = "cycle-2", true
	request.Inputs = value.Map{"previous": []any{"changed prior output"}, "head": "pushed-head", "base": "updated-base", "target": "updated-target"}
	resumed, err := managed.Execute(ctx, request)
	if err != nil || !resumed.Reused || !resumed.Historical || calls != 2 {
		t.Fatal(resumed, err, calls)
	}
	if !value.Equal(dependencyOutcomes([]Outcome{first}), dependencyOutcomes([]Outcome{resumed})) {
		t.Fatal("phase reuse changed dependent input fingerprints")
	}
	// Real plans hand aggregate phase outcomes to body tasks, not bare leaves.
	freshAggregate := aggregate("start", []Outcome{first})
	reusedAggregate := aggregate("start", []Outcome{resumed})
	if !value.Equal(dependencyOutcomes([]Outcome{freshAggregate}), dependencyOutcomes([]Outcome{reusedAggregate})) {
		t.Fatal("nested phase reuse changed dependent input fingerprints")
	}
	if out, err := managed.Execute(ctx, end); err != nil || !out.Reused || calls != 2 {
		t.Fatal(out, err, calls)
	}
	request.Invocation.Instructions = "Changed assignment"
	if _, err := managed.Execute(ctx, request); err == nil || !strings.Contains(err.Error(), "assignment changed") || calls != 2 {
		t.Fatal(err, calls)
	}
	request.Invocation.Instructions = "Review architecture"
	managed.Start.Run, managed.Start.Cycle, managed.Start.Fresh = "run-2", "cycle-1", false
	if out, err := managed.Execute(ctx, request); err != nil || out.Reused || calls != 3 {
		t.Fatal(out, err, calls)
	}
}

func TestBoundaryFirstDeclarationRetainsLaterStageCompletion(t *testing.T) {
	t.Parallel()
	store, err := tasks.New(storage.Locations{Home: t.TempDir()}, "github.com/o/r", "https://github.com/o/r/pull/1", "")
	if err != nil {
		t.Fatal(err)
	}
	guidance := filepath.Join(t.TempDir(), "guidance")
	if err := storage.Atomic(guidance, []byte("review guidance")); err != nil {
		t.Fatal(err)
	}
	blockerCalls, sharedCalls, calls := 0, 0, 0
	worker := workerFunc(func(_ context.Context, r Request) (Outcome, error) {
		calls++
		complete := true
		if r.Invocation.Instructions == "blocker" {
			blockerCalls++
			complete = blockerCalls > 1
		} else {
			sharedCalls++
		}
		report := value.Map{"complete": complete, "findings": []any{}, "evidence": []any{}}
		original, _ := value.Canonical(report)
		id := "fixture-" + strconv.Itoa(calls)
		return recordManagedFixture(t, store, r, Outcome{Complete: complete, Original: original, Report: report, Evidence: id,
			NativeReceipt: value.Map{"taskId": id, "text": string(original), "cost": value.Map{"status": "completed"}}}), nil
	})
	managed := &ManagedWorker{Store: store, Worker: worker, Start: tasks.StartOptions{Run: "run", Cycle: "cycle-1"}, Spec: func(_ context.Context, r Request) (value.Map, error) {
		return value.Map{"repository": store.Subject["repository"], "pr": store.Subject["pr"],
			"task":         value.Map{"id": r.ID, "instructions": r.Invocation.Instructions},
			"skill":        value.Map{"identity": "test:review", "resources": value.Map{"guidance": guidance}},
			"instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{"assignment": r.Inputs},
			"cacheable": false, "go_reviewer_identity": value.MustDigest(r.Invocation),
			"native_review": value.Map{"schema": 2, "required": true, "skill_version": "fixture-v1", "passes": []any{}}}, nil
	}}
	request := scheduledRequest()
	shared := value.Map{"instructions": "shared", "schedule": "start"}
	request.Invocation.Options["tasks"] = []any{
		value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "required": false, "options": value.Map{"execution": "sequential", "reviewers": []any{value.Map{"instructions": "blocker", "schedule": "start"}, shared}}},
		value.Map{"skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"execution": "sequential", "reviewers": []any{shared}}},
	}
	request.Invocation.Options["finalizers"] = []any{}
	e := reviewerEngine(t, managed)
	if out, err := e.Execute(context.Background(), request); err != nil || !out.Complete || sharedCalls != 1 {
		t.Fatal(out, err, sharedCalls)
	}
	// First stage now reaches the shared reviewer. It must find the completed
	// original from the later stage, rather than execute under another task ID.
	managed.Store = &tasks.Store{Root: store.Root, Subject: store.Subject}
	managed.Start.Cycle = "cycle-2"
	if out, err := e.Execute(context.Background(), request); err != nil || !out.Complete || sharedCalls != 1 || blockerCalls != 2 {
		t.Fatal(out, err, sharedCalls, blockerCalls)
	}
	manifest, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	run := value.Obj(value.Obj(manifest["runs"])["run"])
	budget, err := tasks.ReviewBudget(run)
	if err != nil || value.Int(budget["used"]) != 2 || len(value.Obj(value.Obj(run["review_tasks"])["cycle-2"])) != 1 {
		t.Fatal("direct caller's new cycle was not retained or repeated the shared reviewer", run, err)
	}
}
