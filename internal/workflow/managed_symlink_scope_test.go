package workflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestStageBindingsManagedSDKRejectsIncompleteSelectedSymlinkTraversal(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"admission", "reuse", "acceptance"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newNativeContinuationFixture(t)
			f.completeAll = true
			if _, err := tasks.Git(ctx, f.directory, "init"); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(f.directory, "actual", "a.go")
			if err := storage.Atomic(file, []byte("readable scoped source")); err != nil {
				t.Fatal(err)
			}
			if err := storage.Atomic(filepath.Join(f.directory, "outside"), []byte("independent source")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("actual", filepath.Join(f.directory, "selected")); err != nil {
				t.Fatal(err)
			}
			if _, err := tasks.Git(ctx, f.directory, "add", "selected"); err != nil {
				t.Fatal(err)
			}
			index, err := tasks.Git(ctx, f.directory, "ls-files", "--stage", "--", "selected")
			if err != nil || !strings.HasPrefix(string(index), "120000 ") {
				t.Fatal("fixture must select a tracked directory symlink", string(index), err)
			}
			store, err := tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", f.directory)
			if err != nil {
				t.Fatal(err)
			}
			breakTraversal := func() {
				t.Helper()
				if err := os.Symlink("absent-target", filepath.Join(f.directory, "actual", "dangling")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte("edited readable sibling"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			run := func() (Outcome, error) {
				w := f.worker()
				w.Tools = func(r Request) ([]agents.Tool, error) { return ScopedRepositoryTools(f.directory, false, r) }
				backend := w.Backend
				w.Backend = leafBackend(func(ctx context.Context, r agents.Request) (agents.Response, error) {
					payload, err := value.Object([]byte(r.Prompt[strings.IndexByte(r.Prompt, '{'):]))
					if err != nil {
						return agents.Response{}, err
					}
					if payload["assignment"] == f.id+"/0" {
						if payload["role"] != "verifier" {
							t.Fatal("fixture must bypass decision-query traversal", payload)
						}
						read := false
						for _, tool := range r.Agent.Tools {
							if tool.Name == "read_file" {
								if _, err := tool.Execute(ctx, json.RawMessage(`{"path":"selected/a.go"}`)); err != nil {
									return agents.Response{}, err
								}
								read = true
							}
						}
						if !read {
							return agents.Response{}, errors.New("native assignment did not read selected symlink content")
						}
					}
					out, err := backend.Run(ctx, r, nil)
					if boundary == "acceptance" && payload["assignment"] == f.id+"/0" {
						breakTraversal()
					}
					return out, err
				})
				definition := LeafDefinition{Store: store, Config: f.loader, Repository: "github.com/o/r", Directory: f.directory, ReadOnly: true, Execution: func(r Request) (value.Map, error) {
					return w.ExecutionIdentity(r, "fixture-external-runtime-contract"), nil
				}}
				managed := &ManagedWorker{Store: store, Worker: w, Spec: definition.Spec, Start: tasks.StartOptions{Run: f.id, Cycle: f.id}}
				e := Engine{Config: f.loader, Lifecycle: f.control, Worker: managed}
				r := lifecyclePlan(f.id)
				r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-commit-message", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-asd-ste100", "role": "verifier"}}
				r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{"0"}, "2": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{"selected"}, "inputs": []any{}}, "1": value.Map{"paths": []any{}, "inputs": []any{}}, "2": value.Map{"paths": []any{"outside"}, "inputs": []any{}}}}
				return e.Execute(ctx, r)
			}
			if boundary == "admission" {
				breakTraversal()
			}
			out, err := run()
			var before value.Map
			if boundary == "reuse" {
				if err != nil || !out.Complete {
					t.Fatal(out, err)
				}
				before, err = store.Read()
				if err != nil {
					t.Fatal(err)
				}
				breakTraversal()
				if err := f.control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				store, err = tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", f.directory)
				if err != nil {
					t.Fatal(err)
				}
				out, err = run()
			}
			rows := lifecycleTasks(t, out)
			if err == nil || !errors.Is(err, os.ErrNotExist) || rows[0].Complete || rows[0].Reused || rows[1].Complete || !strings.Contains(rows[1].Error, "blocked by dependency") || !rows[2].Complete {
				t.Fatal("incomplete selected tree released stale work or descendants", out, err)
			}
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			if boundary == "reuse" {
				if !rows[2].Reused || !value.Equal(before, manifest) {
					t.Fatal("freshness rejection replaced original results or budgets", out)
				}
				for key, raw := range value.Obj(manifest["entries"]) {
					if err := store.ValidateOriginal(key, value.Obj(value.Obj(raw)["result"])); err != nil {
						t.Fatal(err)
					}
				}
			}
			if boundary == "acceptance" {
				leaf := rows[0]
				ref, err := tasks.NativeReceiptReference(ctx, f.loc, leaf.ID, leaf.Evidence, leaf.Original, leaf.NativeReceipt)
				if err != nil {
					t.Fatal("stale managed result lost terminal SDK evidence", err)
				}
				if _, err := tasks.ValidateNativeReceipt(ctx, f.loc, leaf.ID, ref); err != nil {
					t.Fatal(err)
				}
				found := false
				for _, raw := range value.Obj(manifest["entries"]) {
					entry := value.Obj(raw)
					if value.Obj(value.Obj(entry["components"])["task"])["id"] != f.id+"/0" {
						continue
					}
					claim := value.Obj(entry["claim"])
					stale := value.Obj(claim["stale_result"])
					if claim == nil || stale == nil || entry["result"] != nil || len(value.List(entry["attempts"])) != 1 {
						t.Fatal("stale managed claim/history lost", entry)
					}
					saved, err := storage.Read(filepath.Join(store.Root, "results", value.String(stale["file"])))
					if err != nil || value.MustDigest(saved) != stale["hash"] {
						t.Fatal(saved, err)
					}
					original, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
					if err != nil || string(original) != string(leaf.Original) || !value.Equal(saved["native_receipt"], leaf.NativeReceipt) {
						t.Fatal("stale original bytes/receipt replaced", saved, err)
					}
					found = true
				}
				if !found || rows[0].Report["freshness"] != "needs-refresh" {
					t.Fatal(out, manifest)
				}
			}
			before = value.Clone(manifest).(value.Map)
			if err := os.WriteFile(file, []byte("another readable sibling edit"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := f.control.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			out, err = run()
			if err == nil || out.Complete || !lifecycleTasks(t, out)[2].Reused {
				t.Fatal("unchanged independent work lost reuse", out, err)
			}
			after, err := store.Read()
			if err != nil || !value.Equal(before, after) {
				t.Fatal("blocked continuation reset original claims/results/budgets", err)
			}
			wantSelected, wantDependent := 1, 0
			if boundary == "admission" {
				wantSelected = 0
			}
			if boundary == "reuse" {
				wantDependent = 1
			}
			if f.calls[f.id+"/0"] != wantSelected || f.calls[f.id+"/1"] != wantDependent || f.calls[f.id+"/2"] != 1 {
				t.Fatal("invalid traversal replayed paid work", f.calls)
			}
		})
	}
}

func TestStageBindingsManagedMissingRootDistinguishesTrackedAndUnlistedBrokenLinks(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"absent", "tracked broken link", "ignored unlisted broken link"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			f := newLifecycleFixture(t)
			if mode != "absent" {
				if err := os.Symlink("absent-target", filepath.Join(f.directory, "selected")); err != nil {
					t.Fatal(err)
				}
				if mode == "tracked broken link" {
					if _, err := tasks.Git(ctx, f.directory, "add", "selected"); err != nil {
						t.Fatal(err)
					}
				} else if err := storage.Atomic(filepath.Join(f.directory, ".gitignore"), []byte("selected\n")); err != nil {
					t.Fatal(err)
				}
			}
			paths := []string{"selected"}
			r := Request{ID: "root-inspection", Role: "verifier", Invocation: config.Invocation{Skill: "dk-workflows:dk-code-simplify", Options: value.Map{}}, Binding: &StageBinding{Paths: &paths}}
			spec, err := f.definition.Spec(ctx, r)
			if mode == "absent" {
				if err != nil || spec["cacheable"] != true {
					t.Fatal("genuine absent selected root was rejected", spec, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("existing broken root was masked as absent", spec, err)
			}
		})
	}
}
