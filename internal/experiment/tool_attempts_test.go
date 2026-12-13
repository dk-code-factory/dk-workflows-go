package experiment

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/dk-code-factory/dk-workflows-go/internal/workflow"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func toolEvent(kind, id, status string) agents.Event {
	raw, _ := json.Marshal(value.Map{"callId": id, "name": "search_file", "status": status, "error": "context must be <=100", "arguments": "secret-arguments", "output": "secret-output"})
	return agents.Event{Type: kind, Data: raw}
}

func TestToolAttemptsRecordRejectedCallsWithoutArgumentsOrOutputs(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "tool_attempts.json")
	r := &toolAttemptRecorder{path: path}
	request := workflow.Request{ID: "review"}
	r.observe(request, toolEvent("tool.call", "rejected", "started"))
	r.observe(request, toolEvent("tool.result", "rejected", "invalid_arguments"))
	r.observe(request, toolEvent("tool.call", "handler", "started"))
	r.observe(request, toolEvent("tool.result", "handler", "handler_error"))
	rows, e := r.snapshot()
	if e != nil || len(rows) != 4 || rows[1]["status"] != "invalid_arguments" || rows[1]["error"] != "context must be <=100" {
		t.Fatal(rows, e)
	}
	if _, exists := rows[3]["error"]; exists {
		t.Fatal("arbitrary handler error persisted")
	}
	b, e := os.ReadFile(path)
	if e != nil || strings.Contains(string(b), "secret-") {
		t.Fatal("raw tool data persisted", e)
	}
}

func TestToolAttemptsConcurrentEventsAndObservationFailures(t *testing.T) {
	t.Parallel()
	r := &toolAttemptRecorder{path: filepath.Join(t.TempDir(), "tool_attempts.json")}
	var wg sync.WaitGroup
	for n := 0; n < 20; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.observe(workflow.Request{ID: "review"}, toolEvent("tool.call", "call", "started"))
		}()
	}
	wg.Wait()
	if rows, e := r.snapshot(); e != nil || len(rows) != 20 {
		t.Fatal(rows, e)
	}
	r.observe(workflow.Request{}, agents.Event{Type: "tool.call"})
	if _, e := r.snapshot(); e == nil {
		t.Fatal("missing SDK diagnostics silently accepted")
	}
	file := filepath.Join(t.TempDir(), "file")
	if e := os.WriteFile(file, nil, 0600); e != nil {
		t.Fatal(e)
	}
	broken := &toolAttemptRecorder{path: filepath.Join(file, "attempts.json")}
	broken.observe(workflow.Request{}, toolEvent("tool.call", "call", "started"))
	if _, e := broken.snapshot(); e == nil {
		t.Fatal("failed audit write was lost")
	}
}

type attemptBackend struct {
	fakeBackend
	missingMetadata bool
}

func (b *attemptBackend) Run(ctx context.Context, request agents.Request, emit func(agents.Event)) (agents.Response, error) {
	// The SDK emits this pair even when schema validation rejects the attempt
	// before the workflow's handler logger can observe it.
	var payload value.Map
	if e := json.Unmarshal([]byte(request.Prompt), &payload); e != nil {
		return agents.Response{}, e
	}
	callID := value.String(payload["assignment"]) + "/attempt"
	if b.missingMetadata {
		emit(agents.Event{Type: "tool.call"})
		return b.fakeBackend.Run(ctx, request, emit)
	}
	emit(toolEvent("tool.call", callID, "started"))
	emit(toolEvent("tool.result", callID, "invalid_arguments"))
	return b.fakeBackend.Run(ctx, request, emit)
}

func TestExperimentCancelsWorkWhenAttemptJournalCannotBeTrusted(t *testing.T) {
	t.Parallel()
	root := fixture(t, false)
	run, e := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: "go", Number: 1, Backend: &attemptBackend{missingMetadata: true}, StageTimeout: 15 * time.Second})
	if e == nil || run.Complete || len(run.Receipts) != 1 || !strings.Contains(run.Error, "diagnostic metadata") {
		t.Fatal("unobservable work continued or spending disappeared", run, e)
	}
}

func TestExperimentRetainsPreHandlerAttemptsSeparately(t *testing.T) {
	t.Parallel()
	root := fixture(t, false)
	run, e := Execute(context.Background(), Options{Root: root, Provider: "codex", Mode: "go", Number: 1, Backend: &attemptBackend{}, StageTimeout: 15 * time.Second})
	if e != nil || !run.Complete || len(run.ToolAttempts) != 4 || len(run.Tools) != 0 {
		t.Fatal(run, e)
	}
	if run.ToolAttempts[0]["stage"] != "experiment/0" || run.ToolAttempts[2]["stage"] != "experiment/1" {
		t.Fatal("SDK event mixed assignments")
	}
	var stored []value.Map
	b, e := os.ReadFile(filepath.Join(root, "runs", "1-codex-go", "tool_attempts.json"))
	if e != nil || json.Unmarshal(b, &stored) != nil || len(stored) != 4 {
		t.Fatal("missing attempt journal", e)
	}
	if _, e = storage.Read(filepath.Join(root, "runs", "1-codex-go", "result.json")); e != nil {
		t.Fatal(e)
	}
}
