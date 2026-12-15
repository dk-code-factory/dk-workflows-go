package tasks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestProjectExecutionJSONRoundTripPreservesOriginalsAndNativeAllowances(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	ctx := context.Background()
	_, err := s.Start(ctx, c, StartOptions{Run: "original-run", Cycle: "original-cycle", Limits: value.Map{}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	selection := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	intent := value.Map{"selected_test": selection, "input_tree": "exact-tree", "environment_identity": "original-environment", "integer": json.Number("9007199254740993")}
	id, err := s.BeginProjectExecution(ctx, "original-assignment", "selected-operation", intent)
	if err != nil {
		t.Fatal(err)
	}
	receipt := value.Map{"selected_test": selection, "exit_status": 0, "process_started": true, "process_joined": true, "output": "original bounded output", "integer": json.Number("9007199254740993")}
	ref, err := s.FinishProjectExecution(ctx, "original-assignment", "selected-operation", id, receipt)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root, "results", value.String(ref["file"]))
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The same typed receipt and the decoded JSON form are both idempotent.
	for _, same := range []value.Map{receipt, value.Clone(receipt).(value.Map)} {
		got, err := s.FinishProjectExecution(ctx, "original-assignment", "selected-operation", id, same)
		if err != nil || !value.Equal(ref, got) {
			t.Fatal("typed/decoded receipt collision", got, err)
		}
	}
	reopened := &Store{Root: s.Root, Subject: value.Clone(s.Subject).(value.Map)}
	status, err := reopened.ProjectExecutionStatus(ctx, "original-assignment", "selected-operation")
	if err != nil || status["state"] != "terminal" || !value.Equal(status["execution_receipt"], ref) {
		t.Fatal(status, err)
	}
	retained := value.Obj(status["receipt"])
	if value.Obj(retained["selected_test"])["path"] != selection.Path || value.Obj(retained["selected_test"])["name"] != selection.Name || retained["integer"] != json.Number("9007199254740993") {
		t.Fatal("selection or integer identity changed", retained)
	}
	after, err := reopened.Read()
	if err != nil || !value.Equal(before["entries"], after["entries"]) || !value.Equal(before["runs"], after["runs"]) {
		t.Fatal("project receipt reset native claims or budgets", after, err)
	}
	bytes, err := os.ReadFile(path)
	if err != nil || string(bytes) != string(original) || value.Hash(bytes) != ref["hash"] {
		t.Fatal("roundtrip replaced original receipt bytes", err)
	}
	if _, err = reopened.FinishProjectExecution(ctx, "original-assignment", "selected-operation", id, value.Map{"output": "replacement"}); err == nil {
		t.Fatal("immutable receipt replaced")
	}
}

func TestProjectExecutionDamagedHistoryAndUnknownInspectionDoNotCreate(t *testing.T) {
	t.Parallel()
	for _, bad := range []any{nil, "unknown", []any{}, value.Map{"unknown": nil}} {
		s, _, _ := testStore(t)
		if _, err := s.ProjectExecutionStatus(context.Background(), "unknown-assignment", "unknown-operation"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(s.Manifest()); !os.IsNotExist(err) {
			t.Fatal("unknown inspection created a task manifest", err)
		}
		if err := s.Initialize(context.Background()); err != nil {
			t.Fatal(err)
		}
		m, err := s.Read()
		if err != nil {
			t.Fatal(err)
		}
		m["go_project_executions"] = bad
		if err = storage.Write(s.Manifest(), m); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(s.Manifest())
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.BeginProjectExecution(context.Background(), "assignment", "operation", value.Map{"input": "original"}); err == nil {
			t.Fatal("damaged project history was reset", bad)
		}
		after, err := os.ReadFile(s.Manifest())
		if err != nil || string(before) != string(after) {
			t.Fatal("damaged history rewritten", err)
		}
	}
}

func TestProjectExecutionEncodedBoundsBeforeDurableMutation(t *testing.T) {
	t.Parallel()
	s, _, _ := testStore(t)
	ctx := context.Background()
	if _, err := s.BeginProjectExecution(ctx, "assignment", "operation", value.Map{"input": strings.Repeat("\x01", projectIntentBytes/6)}); err == nil {
		t.Fatal("encoded intent admitted beyond bound")
	}
	if _, err := os.Stat(s.Manifest()); !os.IsNotExist(err) {
		t.Fatal("rejected admission created manifest", err)
	}
	id, err := s.BeginProjectExecution(ctx, "assignment", "operation", value.Map{"input": "bounded"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	for _, receipt := range []value.Map{nil, {"output": strings.Repeat("\x01", projectReceiptBytes/6)}} {
		if _, err = s.FinishProjectExecution(ctx, "assignment", "operation", id, receipt); err == nil {
			t.Fatal("unreadable encoded receipt written")
		}
		if _, err = os.Stat(filepath.Join(s.Root, "results", "project-"+id+".json")); !os.IsNotExist(err) {
			t.Fatal("oversize artifact created", err)
		}
		after, err := os.ReadFile(s.Manifest())
		if err != nil || string(before) != string(after) {
			t.Fatal("rejected finish reset original intent", err)
		}
	}
	status, err := s.ProjectExecutionStatus(ctx, "assignment", "operation")
	if err != nil || status["state"] != "uncertain" || value.Int(status["attempts"]) != 1 {
		t.Fatal(status, err)
	}
	if _, err = s.BeginProjectExecution(ctx, "assignment", "operation", value.Map{"input": "new"}); err == nil {
		t.Fatal("oversize finish authorized replay")
	}
}
