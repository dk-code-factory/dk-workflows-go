package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

type managedAliasFixture struct {
	native                         *nativeContinuationFixture
	store                          *tasks.Store
	scope, logicalFile, actualFile string
}

func newManagedAliasFixture(t *testing.T, scope string) *managedAliasFixture {
	t.Helper()
	f := newNativeContinuationFixture(t)
	f.completeAll = true
	if _, err := tasks.Git(context.Background(), f.directory, "init"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"actual/sub/a.go", "other/sub/a.go", "outside"} {
		if err := storage.Atomic(filepath.Join(f.directory, name), []byte("original source")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("actual", filepath.Join(f.directory, "alias")); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(context.Background(), f.directory, "add", "alias"); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", f.directory)
	if err != nil {
		t.Fatal(err)
	}
	logical := "alias/sub/a.go"
	if strings.HasPrefix(scope, "actual") {
		logical = "actual/sub/a.go"
	}
	return &managedAliasFixture{native: f, store: store, scope: scope, logicalFile: logical, actualFile: filepath.Join(f.directory, "actual/sub/a.go")}
}

func (f *managedAliasFixture) run(t *testing.T, boundary string, mutate func() error) (Outcome, error) {
	t.Helper()
	n := f.native
	w := n.worker()
	w.Tools = func(r Request) ([]agents.Tool, error) { return ScopedRepositoryTools(n.directory, false, r) }
	backend := w.Backend
	w.Backend = leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
		payload, err := value.Object([]byte(r.Prompt[strings.IndexByte(r.Prompt, '{'):]))
		if err != nil {
			return agents.Response{}, err
		}
		observed := ""
		if payload["assignment"] == n.id+"/0" {
			if payload["role"] != "verifier" {
				return agents.Response{}, errors.New("fixture must not rely on repository-decision traversal")
			}
			var list, read *agents.Tool
			for i := range r.Agent.Tools {
				tool := &r.Agent.Tools[i]
				if tool.Name == "list_files" {
					list = tool
				}
				if tool.Name == "read_file" {
					read = tool
				}
			}
			if list == nil || read == nil {
				return agents.Response{}, errors.New("source broker unavailable")
			}
			if boundary == "broker-creation" {
				if err := mutate(); err != nil {
					return agents.Response{}, err
				}
				args, _ := json.Marshal(value.Map{"path": "alias/sub/new.go"})
				if _, err := read.Execute(ctx, args); err == nil {
					return agents.Response{}, errors.New("broker read a file absent from its admitted capture")
				}
			}
			for _, root := range []string{".", f.scope, filepath.ToSlash(filepath.Dir(f.logicalFile))} {
				args, _ := json.Marshal(value.Map{"path": root})
				listed, err := list.Execute(ctx, args)
				if err != nil {
					return agents.Response{}, err
				}
				if !value.Equal(value.Obj(listed)["files"], []any{f.logicalFile}) {
					return agents.Response{}, errors.New("listing lost logical selected source: " + root)
				}
				for _, raw := range value.List(value.Obj(listed)["files"]) {
					args, _ := json.Marshal(value.Map{"path": raw})
					content, err := read.Execute(ctx, args)
					if err != nil {
						return agents.Response{}, err
					}
					if value.Obj(content)["path"] != raw {
						return agents.Response{}, errors.New("list/read logical identities differ")
					}
					observed = value.String(value.Obj(content)["sha256"])
				}
			}
		}
		out, err := backend.Run(ctx, r, nil)
		if err != nil {
			return out, err
		}
		if observed != "" {
			report, err := value.Object([]byte(out.Text))
			if err != nil {
				return out, err
			}
			report["observed_sha256"] = observed
			raw, err := value.Canonical(report)
			if err != nil {
				return out, err
			}
			out.Text = string(raw)
		}
		if boundary == "acceptance" && payload["assignment"] == n.id+"/0" {
			if err := mutate(); err != nil {
				return out, err
			}
		}
		return out, nil
	})
	definition := LeafDefinition{Store: f.store, Config: n.loader, Repository: "github.com/o/r", Directory: n.directory, ReadOnly: true, Execution: func(r Request) (value.Map, error) {
		return w.ExecutionIdentity(r, "fixture-external-runtime-contract"), nil
	}}
	preparations := 0
	spec := func(ctx context.Context, r Request) (value.Map, error) {
		if r.ID == n.id+"/0" {
			preparations++
			if boundary == "admission" && preparations == 2 {
				if err := mutate(); err != nil {
					return nil, err
				}
			}
		}
		return definition.Spec(ctx, r)
	}
	m := &ManagedWorker{Store: f.store, Worker: w, Spec: spec, Start: tasks.StartOptions{Run: n.id, Cycle: n.id}}
	e := Engine{Config: n.loader, Lifecycle: n.control, Worker: m}
	r := lifecyclePlan(n.id)
	r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-commit-message", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-asd-ste100", "role": "verifier"}}
	r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{f.scope}, "inputs": []any{}}, "1": value.Map{"paths": []any{}, "inputs": []any{}}, "2": value.Map{"paths": []any{"outside"}, "inputs": []any{}}}}
	return e.Execute(context.Background(), r)
}

func TestStageBindingsManagedLogicalAliasesCaptureBytesAtEveryBoundary(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"actual/sub", "alias", "alias/sub", "alias/sub/a.go"} {
		for _, boundary := range []string{"admission", "reuse", "acceptance"} {
			t.Run(scope+"/"+boundary, func(t *testing.T) {
				t.Parallel()
				f := newManagedAliasFixture(t, scope)
				ctx := context.Background()
				mutate := func() error { return os.WriteFile(f.actualFile, []byte("edited source"), 0600) }
				var before value.Map
				if boundary == "reuse" {
					out, err := f.run(t, "", nil)
					if err != nil || !out.Complete || lifecycleTasks(t, out)[0].Report["observed_sha256"] != value.Hash([]byte("original source")) {
						t.Fatal(out, err)
					}
					before, _ = f.store.Read()
					if err := mutate(); err != nil {
						t.Fatal(err)
					}
					if err := f.native.control.Resume(ctx); err != nil {
						t.Fatal(err)
					}
				}
				out, err := f.run(t, boundary, mutate)
				rows := lifecycleTasks(t, out)
				if err == nil || rows[0].Complete || rows[1].Complete || !rows[2].Complete {
					t.Fatal("selected bytes escaped source freshness", out, err)
				}
				manifest, err := f.store.Read()
				if err != nil {
					t.Fatal(err)
				}
				if boundary == "reuse" {
					if !rows[2].Reused || !value.Equal(before, manifest) {
						t.Fatal("alias invalidation replaced original work or budget", out)
					}
					for key, raw := range value.Obj(manifest["entries"]) {
						if err := f.store.ValidateOriginal(key, value.Obj(value.Obj(raw)["result"])); err != nil {
							t.Fatal(err)
						}
					}
				}
				if boundary == "acceptance" {
					leaf := rows[0]
					ref, err := tasks.NativeReceiptReference(ctx, f.native.loc, leaf.ID, leaf.Evidence, leaf.Original, leaf.NativeReceipt)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := tasks.ValidateNativeReceipt(ctx, f.native.loc, leaf.ID, ref); err != nil {
						t.Fatal(err)
					}
					if leaf.Report["freshness"] != "needs-refresh" || leaf.Report["observed_sha256"] != value.Hash([]byte("original source")) {
						t.Fatal(leaf)
					}
				}
				selectedCalls := 1
				dependentCalls := 0
				if boundary == "admission" {
					selectedCalls = 0
				}
				if boundary == "reuse" {
					dependentCalls = 1
				}
				before = value.Clone(manifest).(value.Map)
				if err := f.native.control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				out, err = f.run(t, "", nil)
				if err == nil || out.Complete || !lifecycleTasks(t, out)[2].Reused {
					t.Fatal(out, err)
				}
				after, _ := f.store.Read()
				if !value.Equal(before, after) || f.native.calls[f.native.id+"/0"] != selectedCalls || f.native.calls[f.native.id+"/1"] != dependentCalls || f.native.calls[f.native.id+"/2"] != 1 {
					t.Fatal("alias refresh reset claims/originals/budgets", f.native.calls)
				}
			})
		}
	}
}

func TestStageBindingsManagedAliasLifecycleChangesInvalidateOnlyConsumers(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"alias/sub", "alias/sub/a.go"} {
		for _, change := range []string{"create", "delete", "rename", "repoint"} {
			t.Run(scope+"/"+change, func(t *testing.T) {
				t.Parallel()
				f := newManagedAliasFixture(t, scope)
				ctx := context.Background()
				out, err := f.run(t, "", nil)
				if err != nil || !out.Complete {
					t.Fatal(out, err)
				}
				before, _ := f.store.Read()
				switch change {
				case "create":
					if strings.HasSuffix(scope, "a.go") {
						if err := os.Remove(f.actualFile); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink("../../other/sub/a.go", f.actualFile); err != nil {
							t.Fatal(err)
						}
					} else if err := storage.Atomic(filepath.Join(f.native.directory, "actual/sub/new.go"), []byte("new source")); err != nil {
						t.Fatal(err)
					}
				case "delete":
					err = os.Remove(f.actualFile)
				case "rename":
					err = os.Rename(f.actualFile, filepath.Join(filepath.Dir(f.actualFile), "renamed.go"))
				case "repoint":
					if err = os.Remove(filepath.Join(f.native.directory, "alias")); err == nil {
						err = os.Symlink("other", filepath.Join(f.native.directory, "alias"))
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := f.native.control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				out, err = f.run(t, "", nil)
				rows := lifecycleTasks(t, out)
				if err == nil || rows[0].Complete || rows[1].Complete || !rows[2].Reused {
					t.Fatal("alias path change escaped capture", out, err)
				}
				after, _ := f.store.Read()
				if !value.Equal(before, after) {
					t.Fatal("path invalidation mutated original state")
				}
			})
		}
	}
}

func TestStageBindingsManagedAliasBrokerRejectsFilesCreatedAfterCapture(t *testing.T) {
	t.Parallel()
	f := newManagedAliasFixture(t, "alias/sub")
	out, err := f.run(t, "broker-creation", func() error {
		return storage.Atomic(filepath.Join(f.native.directory, "actual/sub/new.go"), []byte("created after capture"))
	})
	rows := lifecycleTasks(t, out)
	if err == nil || rows[0].Complete || rows[1].Complete || !rows[2].Complete || rows[0].Report["freshness"] != "needs-refresh" || rows[0].Report["observed_sha256"] != value.Hash([]byte("original source")) || f.native.calls[f.native.id+"/0"] != 1 {
		t.Fatal("new unadmitted source escaped broker/acceptance protection", out, err, f.native.calls)
	}
}

func TestStageBindingsManagedAliasesRejectIgnoredAndOutsideSources(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ignored", "outside"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newManagedAliasFixture(t, "alias/sub")
			secret := []byte("private ignored source must not enter snapshots")
			if mode == "ignored" {
				if err := storage.Atomic(filepath.Join(f.native.directory, ".gitignore"), []byte("actual/sub/secret.env\n")); err != nil {
					t.Fatal(err)
				}
				if err := storage.Atomic(filepath.Join(f.native.directory, "actual/sub/secret.env"), secret); err != nil {
					t.Fatal(err)
				}
			} else {
				outside := t.TempDir()
				if err := storage.Atomic(filepath.Join(outside, "sub/a.go"), secret); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(f.native.directory, "alias")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(f.native.directory, "alias")); err != nil {
					t.Fatal(err)
				}
			}
			out, err := f.run(t, "", nil)
			if err == nil || out.Complete || f.native.calls[f.native.id+"/0"] != 0 || f.native.calls[f.native.id+"/1"] != 0 {
				t.Fatal("unadmitted physical source reached native work", out, err)
			}
			paths := []string{"alias/sub"}
			tools, err := ScopedRepositoryTools(f.native.directory, false, Request{Binding: &StageBinding{Paths: &paths}})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "outside" {
				for _, tool := range tools {
					if tool.Name == "read_file" {
						if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"alias/sub/a.go"}`)); err == nil {
							t.Fatal("broker escaped checkout")
						}
					}
				}
			}
			entries, err := os.ReadDir(filepath.Join(f.store.Root, "inputs"))
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				raw, err := os.ReadFile(filepath.Join(f.store.Root, "inputs", entry.Name()))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(raw), string(secret)) || strings.Contains(string(raw), value.Hash(secret)) {
					t.Fatal("ignored/outside secret was snapshotted")
				}
			}
		})
	}
}

func TestStageBindingsStandaloneAliasListingsRoundTripToReads(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"alias", "alias/sub", "alias/sub/a.go"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			f := newManagedAliasFixture(t, scope)
			paths := []string{scope}
			tools, err := ScopedRepositoryTools(f.native.directory, false, Request{Binding: &StageBinding{Paths: &paths}})
			if err != nil {
				t.Fatal(err)
			}
			var list, read *agents.Tool
			for i := range tools {
				if tools[i].Name == "list_files" {
					list = &tools[i]
				}
				if tools[i].Name == "read_file" {
					read = &tools[i]
				}
			}
			for _, root := range []string{".", scope} {
				args, _ := json.Marshal(value.Map{"path": root})
				out, err := list.Execute(context.Background(), args)
				if err != nil || !value.Equal(value.Obj(out)["files"], []any{f.logicalFile}) {
					t.Fatal(out, err)
				}
				for _, path := range value.List(value.Obj(out)["files"]) {
					args, _ := json.Marshal(value.Map{"path": path})
					if _, err := read.Execute(context.Background(), args); err != nil {
						t.Fatal("listed logical name cannot be read", path, err)
					}
				}
			}
		})
	}
}

func TestStageBindingsManagedAliasesRetainUnrelatedIgnoredInputGuard(t *testing.T) {
	t.Parallel()
	f := newManagedAliasFixture(t, "alias/sub")
	if err := storage.Atomic(filepath.Join(f.native.directory, ".gitignore"), []byte("private.env\n")); err != nil {
		t.Fatal(err)
	}
	if err := storage.Atomic(filepath.Join(f.native.directory, "private.env"), []byte("unrelated private input")); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, "", nil); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	before, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.native.control.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	out, err := f.run(t, "", nil)
	if err == nil || out.Complete {
		t.Fatal("narrow alias scope bypassed global ignored-input reuse guard", out, err)
	}
	after, err := f.store.Read()
	if err != nil || !value.Equal(before, after) || f.native.calls[f.native.id+"/0"] != 1 || f.native.calls[f.native.id+"/1"] != 1 || f.native.calls[f.native.id+"/2"] != 1 {
		t.Fatal("uncacheable continuation replayed work or changed originals", err, f.native.calls)
	}
}
