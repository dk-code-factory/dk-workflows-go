package workflow

import (
	"context"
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
	for _, kind := range []string{"policy", "runtime", "instruction"} {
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
	base := &SDKWorker{Provider: agents.Codex, Model: "fixture-model", Config: config.Loader{Locations: loc}, Repository: "github.com/o/r", Backend: leafBackend(func(context.Context, agents.Request) (agents.Response, error) {
		calls++
		return agents.Response{Text: `{"complete":true,"findings":[],"evidence":[],"summary":"current source assessed","candidates":[],"questions":[]}`}, nil
	})}
	worker := DecisionInvestigator{Base: base, Store: store, Locations: loc, Directory: checkout, Start: tasks.StartOptions{Run: id, Cycle: "original-cycle"}}
	input := value.Map{"pr": "https://github.com/o/r/pull/9", "source": "proof-one", "instruction": "Inspect current PR decisions"}
	if _, err = worker.Investigate(ctx, "maintenance", input); err != nil {
		t.Fatal(err)
	}
	ctx = context.WithValue(context.WithValue(ctx, fixRefreshKey{}, true), fixLifecycleKey{}, control)
	input["source"] = "proof-two"
	if _, err = worker.Investigate(ctx, "maintenance", input); err != nil {
		t.Fatal("legitimate changed PR proof not refreshed", err)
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
