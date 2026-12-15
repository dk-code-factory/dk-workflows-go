package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func nestedImplementationFixture(t *testing.T) (*implementationFixture, string) {
	t.Helper()
	f := newImplementationFixture(t)
	root := f.directory
	nested := filepath.Join(root, "sub")
	if err := os.Mkdir(nested, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "a.go"), []byte("before\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "sub/a.go"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "-m", "Nested"}} {
		if _, err := tasks.Git(context.Background(), root, args...); err != nil {
			t.Fatal(err)
		}
	}
	f.directory, f.sdk.Directory, f.runtime.Directory = nested, nested, nested
	f.workspace, f.runtime.Workspace = nil, nil
	definition := LeafDefinition{Store: f.store, Directory: nested, Config: config.Loader{Locations: f.loc}, Execution: func(r Request) (value.Map, error) {
		return f.sdk.ExecutionIdentity(r, "implementation-offline-fixture-v1"), nil
	}}
	f.managed.Spec = definition.Spec
	f.effects = []fileEffect{{Kind: "modify", Path: "a.go", Expected: value.Hash([]byte("before\n")), ExpectedMode: 0644, Content: "after\n", Mode: 0644}}
	return f, root
}
func TestManagedImplementationNestedLeafIndexAndRecovery(t *testing.T) {
	t.Parallel()
	for _, interrupted := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "interrupted"}[interrupted], func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			f, root := nestedImplementationFixture(t)
			original, err := gitstate.SourceIndexEvidence(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			if value.Obj(original["entries"])["sub/a.go"] == nil || value.Obj(original["entries"])["modify.go"] == nil {
				t.Fatal("not complete original root-relative index", original)
			}
			if interrupted {
				f.fault = func(point string) error {
					if point == "after-application" {
						return errors.New("lost observation")
					}
					return nil
				}
			}
			first, err := f.executeContext(ctx)
			if interrupted {
				if err == nil || first.Complete {
					t.Fatal(first, err)
				}
			} else if err != nil || !first.Complete {
				t.Fatal(first, err)
			}
			rows, err := f.store.SourceEdits("")
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			envelope := value.Clone(rows[0]["envelope"])
			if !value.Equal(value.Obj(value.Obj(envelope)["intent"])["index"], original) {
				t.Fatal("intent changed original index boundary")
			}
			before, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			restarted := &Runtime{Locations: f.loc, Directory: f.directory, Repository: f.runtime.Repository, Effects: f.store}
			if err = restarted.ReconcileImplementationEffects(ctx); err != nil {
				t.Fatal(err)
			}
			rows, err = f.store.SourceEdits("")
			if err != nil || value.Obj(rows[0]["observation"])["disposition"] != "applied" || !value.Equal(rows[0]["envelope"], envelope) {
				t.Fatal(rows, err)
			}
			if !value.Equal(value.Obj(rows[0]["observation"])["index"], original) {
				t.Fatal("observation index changed")
			}
			after, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			for key, raw := range value.Obj(before["entries"]) {
				a, b := value.Merge(value.Obj(raw), value.Map{}), value.Merge(value.Obj(value.Obj(after["entries"])[key]), value.Map{})
				delete(a, "go_source_edits")
				delete(b, "go_source_edits")
				if !value.Equal(a, b) {
					t.Fatal("read recovery changed original claims/native/allowances", a, b)
				}
			}
			if !interrupted {
				f.fault = nil
				second, err := f.executeContext(ctx)
				if err != nil || !second.Complete || !second.Reused || f.calls != 1 || !value.Equal(first.NativeEvidence, second.NativeEvidence) {
					t.Fatal(second, err, f.calls)
				}
			}
		})
	}
}
func TestManagedImplementationNestedLeafForeignIndexHistory(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"staged", "index-flags", "history"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			f, root := nestedImplementationFixture(t)
			f.fault = func(point string) error {
				if point != "after-application" {
					return nil
				}
				args := []string{}
				switch damage {
				case "staged":
					if err := os.WriteFile(filepath.Join(root, "modify.go"), []byte("foreign\n"), 0644); err != nil {
						return err
					}
					args = []string{"add", "modify.go"}
				case "index-flags":
					args = []string{"update-index", "--assume-unchanged", "modify.go"}
				case "history":
					args = []string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "--quiet", "-m", "Foreign"}
				}
				_, err := tasks.Git(ctx, root, args...)
				return errors.Join(err, errors.New("lost observation after foreign index/history"))
			}
			out, err := f.executeContext(ctx)
			if err == nil || out.Complete {
				t.Fatal(out, err)
			}
			foreign, err := gitstate.SourceIndexEvidence(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			if err = f.runtime.ReconcileImplementationEffects(ctx); err == nil {
				t.Fatal("foreign outside-subtree index/history accepted")
			}
			current, err := gitstate.SourceIndexEvidence(ctx, root)
			if err != nil || !value.Equal(current, foreign) {
				t.Fatal("foreign evidence changed", current, err)
			}
			rows, err := f.store.SourceEdits("")
			if err != nil || value.Obj(rows[0]["observation"])["disposition"] != "uncertain" {
				t.Fatal(rows, err)
			}
			data, err := os.ReadFile(filepath.Join(f.directory, "a.go"))
			if err != nil || string(data) != "after\n" || f.calls != 1 {
				t.Fatal("edit replayed or removed", string(data), err, f.calls)
			}
		})
	}
}
