package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestValidationProfileRestartPreservesOriginalRequestAndPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	loader := config.Loader{Locations: loc}
	path, _ := loader.ScopePath("")
	if err := storage.Write(path, value.Map{"validation": value.Map{"broad_location": "local", "constraints": []any{"no_local_broad"}}}); err != nil {
		t.Fatal(err)
	}
	originalReady := make(chan *config.ValidationProfile, 1)
	var original *config.ValidationProfile
	first, err := New(ctx, loc, func(_ context.Context, id string, in Input) (value.Map, error) {
		originalReady <- in.SelectedValidation
		control, err := tasks.OpenWorkflow(loc, id, in.Directory)
		if err != nil {
			return nil, err
		}
		if err = control.Admit(ctx, "fixture-execution"); err != nil {
			return nil, err
		}
		return value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := first.Close(shutdown); err != nil {
			t.Error(err)
		}
	})
	in := inputFixture(t)
	in.Validation = &config.ValidationOptions{BroadLocation: "ci", TargetedTests: []config.GoTestSelection{{Path: "retained_test.go", Name: "TestOriginal"}}}
	accepted, err := first.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	// Public status/accepted values must not expose the manager's mutable profile.
	value.Obj(accepted["validation_profile"])["broad_location"] = "local"
	firstResult := waitTerminal(t, first, id)
	if firstResult["state"] != "blocked" || firstResult["error"] != nil {
		t.Fatal("first runner failed unexpectedly", firstResult)
	}
	original = <-originalReady
	closeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err = first.Close(closeCtx); err != nil {
		t.Fatal(err)
	}
	if original == nil || original.BroadLocation != "ci" || original.Provenance != "invocation" || len(original.Constraints) != 1 || original.Constraints[0].Source != path || original.TestProvenance != "invocation" || len(original.TargetedTests) != 1 || original.TargetedTests[0].Name != "TestOriginal" {
		t.Fatal(original)
	}
	// The original source changes; resume must not silently reselect a profile or
	// remove original restrictions. Fresh admission, not request replacement,
	// determines whether execution may proceed under the changed policy.
	if err = storage.Write(path, value.Map{"validation": value.Map{"broad_location": "local"}}); err != nil {
		t.Fatal(err)
	}
	var resumedCalls atomic.Int32
	second, err := New(ctx, loc, func(_ context.Context, _ string, resumed Input) (value.Map, error) {
		resumedCalls.Add(1)
		if resumed.Request != in.Request || !value.Equal(resumed.Validation, in.Validation) || !value.Equal(resumed.SelectedValidation, original) {
			return nil, errors.New("resume replaced accepted authority")
		}
		if err := loader.CheckValidation(resumed.SelectedValidation, resumed.Validation); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
			return nil, errors.New("changed policy admitted old permission")
		}
		return value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := second.Close(shutdown); err != nil {
			t.Error(err)
		}
	})
	if _, err = second.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	resumed := waitTerminal(t, second, id)
	if resumed["state"] != "blocked" || resumed["error"] != nil {
		t.Fatal("forwarding or stale-policy assertion failed in runner", resumed)
	}
	if resumedCalls.Load() != 1 {
		t.Fatal(resumedCalls.Load())
	}
	raw, err := os.ReadFile(filepath.Join(second.root, id, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r record
	if err = decodeRecord(raw, &r); err != nil {
		t.Fatal(err)
	}
	if !value.Equal(r.ValidationProfile, original) || r.Input.Request != in.Request {
		t.Fatal("saved profile or original request changed")
	}
	// Missing/corrupt profile never reconstructs permissive defaults.
	var damaged value.Map
	if err = json.Unmarshal(raw, &damaged); err != nil {
		t.Fatal(err)
	}
	delete(damaged, "validation_profile")
	if err = storage.Write(filepath.Join(second.root, id, "run.json"), damaged); err != nil {
		t.Fatal(err)
	}
	if _, err = second.Status(id); err == nil {
		t.Fatal("missing retained profile reset to defaults")
	}
	if _, err = second.Resume(ctx, id, tasks.Continuation{}); err == nil {
		t.Fatal("damaged profile resumed")
	}
}
