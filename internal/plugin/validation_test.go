package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	var original *config.ValidationProfile
	first, err := New(ctx, loc, func(_ context.Context, id string, in Input) (value.Map, error) {
		original = in.SelectedValidation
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
	in := inputFixture(t)
	in.Validation = &config.ValidationOptions{BroadLocation: "ci"}
	accepted, err := first.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	// Public status/accepted values must not expose the manager's mutable profile.
	value.Obj(accepted["validation_profile"])["broad_location"] = "local"
	waitTerminal(t, first, id)
	closeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err = first.Close(closeCtx); err != nil {
		t.Fatal(err)
	}
	if original == nil || original.BroadLocation != "ci" || original.Provenance != "invocation" || len(original.Constraints) != 1 || original.Constraints[0].Source != path {
		t.Fatal(original)
	}
	// The original source changes; resume must not silently reselect a profile or
	// remove original restrictions. Fresh admission, not request replacement,
	// determines whether execution may proceed under the changed policy.
	if err = storage.Write(path, value.Map{"validation": value.Map{"broad_location": "local"}}); err != nil {
		t.Fatal(err)
	}
	resumedCalls := 0
	second, err := New(ctx, loc, func(_ context.Context, _ string, resumed Input) (value.Map, error) {
		resumedCalls++
		if resumed.Request != in.Request || !value.Equal(resumed.Validation, in.Validation) || !value.Equal(resumed.SelectedValidation, original) {
			return nil, errors.New("resume replaced accepted authority")
		}
		if err := loader.CheckValidation(resumed.SelectedValidation, resumed.Validation); err == nil {
			return nil, errors.New("changed policy admitted old permission")
		}
		return value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(closeCtx)
	if _, err = second.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, second, id)
	if resumedCalls != 1 {
		t.Fatal(resumedCalls)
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
