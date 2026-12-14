package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestManagedLegacySnapshotOnlyAttemptNeverReplays(t *testing.T) {
	t.Parallel()
	for _, definition := range []string{"leaf", "custom"} {
		t.Run(definition, func(t *testing.T) {
			t.Parallel()
			f := newLifecycleFixture(t)
			spec := f.definition.Spec
			snapshots := 0
			if definition == "custom" {
				spec = func(ctx context.Context, r Request) (value.Map, error) {
					// Includes investigator-style definitions that retain their own inputs.
					if _, err := os.Stat(f.store.Manifest()); err != nil {
						return nil, errors.New("custom definition ran before subject initialization")
					}
					snapshots++
					file := filepath.Join(f.store.Root, "inputs", "custom.json")
					if err := storage.Atomic(file, []byte(`{"assignment":"custom"}`)); err != nil {
						return nil, err
					}
					return value.Map{"repository": f.store.Subject["repository"], "pr": f.store.Subject["pr"], "task": value.Map{"id": r.ID, "instructions": "custom investigation"}, "skill": value.Map{"identity": "custom:investigator", "resources": value.Map{"guidance": file}}, "instructions": value.Map{}, "inputs": value.Map{"assignment": file}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true, "native_review": value.Map{"schema": 2, "required": true, "skill_version": "fixture-v1", "passes": []any{}}}, nil
				}
			}
			calls := 0
			managed := ManagedWorker{Store: f.store, Spec: spec, Start: tasks.StartOptions{Run: f.id, Cycle: f.id}, Worker: workerFunc(func(context.Context, Request) (Outcome, error) {
				calls++
				return Outcome{Accepted: true}, errors.New("accepted launch lost terminal transport")
			})}
			request := Request{ID: f.id + "/0", Role: "reviewer"}
			if _, err := managed.Execute(context.Background(), request); err == nil || calls != 1 {
				t.Fatal("first unknown attempt was not retained", err, calls)
			}
			original, err := f.store.Read()
			if err != nil || len(value.Obj(original["entries"])) != 1 || len(value.Obj(original["runs"])) != 1 {
				t.Fatal(original, err)
			}
			// Recreate the base-version first-attempt shape: an assignment snapshot but
			// no head-only existence marker, capture history, result or manifest.
			for _, name := range []string{"retained", "manifest.json"} {
				if err = os.Remove(filepath.Join(f.store.Root, name)); err != nil {
					t.Fatal(err)
				}
			}
			entries, err := os.ReadDir(filepath.Join(f.store.Root, "inputs"))
			if err != nil {
				t.Fatal(err)
			}
			retained := 0
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), "capture-") {
					if err = os.Remove(filepath.Join(f.store.Root, "inputs", entry.Name())); err != nil {
						t.Fatal(err)
					}
				} else {
					retained++
				}
			}
			if retained == 0 {
				t.Fatal("legacy assignment snapshot missing")
			}
			if _, err = os.Stat(filepath.Join(f.store.Root, "results")); !os.IsNotExist(err) {
				t.Fatal("fixture has terminal evidence", err)
			}
			managed.Store = &tasks.Store{Root: f.store.Root, Subject: f.store.Subject}
			beforeSnapshots := snapshots
			ctx := tasks.WithContinuation(context.Background(), tasks.Continuation{Retry: true})
			if _, err = managed.Execute(ctx, request); err == nil || calls != 1 || snapshots != beforeSnapshots {
				t.Fatal("legacy uncertain launch replayed or re-prepared", err, calls, snapshots)
			}
			if _, err = os.Stat(f.store.Manifest()); !os.IsNotExist(err) {
				t.Fatal("legacy allowance/claim history reset", err)
			}
		})
	}
}

func TestStandaloneLeafDefinitionInitializesBeforeSnapshot(t *testing.T) {
	t.Parallel()
	f := newLifecycleFixture(t)
	request := Request{ID: "standalone", Role: "reviewer"}
	if _, err := f.definition.Spec(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	m, err := f.store.Read()
	if err != nil || len(value.Obj(m["entries"])) != 0 || len(value.Obj(m["runs"])) != 0 {
		t.Fatal("preparation consumed an attempt or lacked a manifest", m, err)
	}
	files, err := os.ReadDir(filepath.Join(f.store.Root, "inputs"))
	if err != nil || len(files) != 1 {
		t.Fatal("snapshot was not captured", files, err)
	}
}
