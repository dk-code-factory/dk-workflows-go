package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestFeedbackMaintenanceRefreshKeepsIdentityBudgetAndControls(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"policy", "runtime", "instruction", "structured"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			testFeedbackMaintenanceRefresh(t, kind)
		})
	}
}

func testFeedbackMaintenanceRefresh(t *testing.T, kind string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loc, checkout := storage.Locations{Home: t.TempDir()}, t.TempDir()
	store, err := decisions.New(loc, "github.com/o/r", checkout)
	if err != nil {
		t.Fatal(err)
	}
	id := tasks.ID()
	control, err := tasks.CreateWorkflow(ctx, loc, id, checkout)
	if err != nil {
		t.Fatal(err)
	}
	if err = control.Transition(ctx, "running"); err != nil {
		t.Fatal(err)
	}
	if err = control.Admit(ctx, "original feedback authority"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	provider := agents.Codex
	if kind == "structured" {
		provider = agents.Claude
	}
	base := &SDKWorker{Provider: provider, Model: "fixture-model", Config: config.Loader{Locations: loc}, Repository: "github.com/o/r", Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		calls++
		const accepted = `{"complete":true,"findings":[],"evidence":[],"summary":"current source assessed","candidates":[],"questions":[]}`
		if provider == agents.Claude {
			return agents.Response{Text: "Investigation finished. " + accepted, Structured: json.RawMessage(accepted)}, nil
		}
		return agents.Response{Text: accepted}, nil
	})}
	worker := DecisionInvestigator{Base: base, Store: store, Locations: loc, Directory: checkout, Start: tasks.StartOptions{Run: id, Cycle: "original-cycle"}}
	input := value.Map{"pr": "https://github.com/o/r/pull/9", "source": "proof-one", "instruction": "Inspect current PR decisions"}
	first, err := worker.Investigate(ctx, "maintenance", input)
	if err != nil {
		t.Fatal(err)
	}
	nativeRoot, err := loc.Path("tasks")
	if err != nil {
		t.Fatal(err)
	}
	originalPath := filepath.Join(nativeRoot, "native-results", value.String(first["execution_evidence"])+".json")
	originalBytes, err := os.ReadFile(originalPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(context.WithValue(ctx, fixRefreshKey{}, true), fixLifecycleKey{}, control)
	input["source"] = "proof-two"
	refreshed, err := worker.Investigate(ctx, "maintenance", input)
	if err != nil {
		t.Fatal("legitimate changed PR proof not refreshed", err)
	}
	if again, err := os.ReadFile(originalPath); err != nil || !bytes.Equal(again, originalBytes) || first["execution_evidence"] == refreshed["execution_evidence"] {
		t.Fatal("refresh did not retain the exact prior SDK envelope and record a distinct result", err)
	}
	owner, err := tasks.NewRepository(loc, "github.com/o/r", checkout)
	if err != nil {
		t.Fatal(err)
	}
	before, err := owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(value.Obj(before["entries"])) != 1 {
		t.Fatal("refresh replaced task identity or missed native work", calls, before)
	}
	if _, err = worker.Investigate(ctx, "maintenance", input); err != nil || calls != 2 {
		t.Fatal("unchanged maintenance failed to converge", err, calls)
	}
	if kind == "structured" {
		input["source"] = "proof-three"
		path := filepath.Join(nativeRoot, "native-results", value.String(refreshed["execution_evidence"])+".json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// A changed raw SDK field must still invalidate the exact envelope,
		// even though the structured report used for acceptance is unchanged.
		damaged := bytes.Replace(raw, []byte("Investigation finished."), []byte("Investigation altered."), 1)
		if bytes.Equal(raw, damaged) {
			t.Fatal("missing distinct SDK text in retained structured result")
		}
		if err = os.WriteFile(path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err = worker.Investigate(ctx, "maintenance", input); err == nil || !strings.Contains(err.Error(), "sdk_authority_mismatch") || calls != 2 {
			t.Fatal("damaged original SDK envelope admitted maintenance refresh", err, calls)
		}
		after, err := owner.Read()
		if err != nil || !value.Equal(before, after) {
			t.Fatal("damaged original granted work or altered the task ledger", err)
		}
		return
	}
	{
		oldPolicy, oldModel, oldInstruction := store.Policy, base.Model, input["instruction"]
		input["source"] = "proof-three"
		switch kind {
		case "policy":
			store.Policy.Authors = []string{"a-maintainer"}
		case "runtime":
			base.Model = "another-fixture-model"
		case "instruction":
			input["instruction"] = "Replace the agreed scope"
		}
		_, err := worker.Investigate(ctx, "maintenance", input)
		store.Policy, base.Model, input["instruction"] = oldPolicy, oldModel, oldInstruction
		if err == nil || calls != 2 {
			t.Fatal("changed controls granted automatic refresh", kind, err, calls)
		}
	}
	input["source"] = "proof-two"
	if _, err = worker.Investigate(ctx, "maintenance", input); err != nil || calls != 2 {
		t.Fatal("rejected controls damaged valid original", err, calls)
	}
	after, err := owner.Read()
	if err != nil || !value.Equal(before["runs"], after["runs"]) {
		t.Fatal("reentry/failed control changed original consumed allowances", err, before["runs"], after["runs"])
	}
}
