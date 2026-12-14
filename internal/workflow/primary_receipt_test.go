package workflow

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func primaryReceiptFixture(t *testing.T, damage string) (*nativeContinuationFixture, *tasks.Store, func(context.Context) (Outcome, error)) {
	t.Helper()
	f := newNativeContinuationFixture(t)
	f.completeAll = true
	if _, err := tasks.Git(context.Background(), f.directory, "init"); err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(f.loc, "github.com/o/r", "https://github.com/o/r/pull/1", f.directory)
	if err != nil {
		t.Fatal(err)
	}
	run := func(ctx context.Context) (Outcome, error) {
		sdk := f.worker()
		worker := workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			out, err := sdk.Execute(ctx, r)
			if r.ID == f.id+"/0" && out.NativeReceipt != nil {
				receipt := out.NativeReceipt
				cost := value.Obj(receipt["cost"])
				switch damage {
				case "text":
					receipt["text"] = "foreign original bytes"
				case "task":
					receipt["taskId"], out.Evidence = tasks.ID(), ""
					out.Evidence = value.String(receipt["taskId"])
				case "cost task":
					cost["taskId"] = tasks.ID()
				case "provider":
					cost["provider"] = "foreign"
				case "agent":
					cost["agent"] = "foreign"
				case "missing authority":
					if err := os.Remove(filepath.Join(filepath.Dir(store.Root), "native-results", out.Evidence+".json")); err != nil {
						return out, err
					}
				case "foreign authority":
					path := filepath.Join(filepath.Dir(store.Root), "native-results", out.Evidence+".json")
					authority, e := storage.Read(path)
					if e != nil {
						return out, e
					}
					authority["assignment"] = "foreign"
					if e = storage.Write(path, authority); e != nil {
						return out, e
					}
				}
			}
			return out, err
		})
		definition := LeafDefinition{Store: store, Config: f.loader, Directory: f.directory, ReadOnly: true, Execution: func(r Request) (value.Map, error) {
			return sdk.ExecutionIdentity(r, "offline-primary-receipt-runtime"), nil
		}}
		managed := &ManagedWorker{Store: store, Worker: worker, Start: tasks.StartOptions{Run: f.id, Cycle: f.id}, Spec: func(ctx context.Context, r Request) (value.Map, error) {
			return definition.spec(ctx, r, filepath.Join(f.runtime, ".universal-runtime"))
		}}
		engine := Engine{Config: f.loader, Lifecycle: f.control, Worker: managed}
		request := f.request()
		request.Inputs = value.Map{}
		return engine.Execute(tasks.WithContinuation(ctx, tasks.Continuation{}), request)
	}
	return f, store, run
}

func TestPrimarySDKReceiptCorruptionBlocksInitialCompletionAndDependents(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"text", "task", "cost task", "provider", "agent", "missing authority", "foreign authority"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			f, store, run := primaryReceiptFixture(t, damage)
			out, err := run(ctx)
			if err == nil || out.Complete || f.calls[f.id+"/0"] != 1 || f.calls[f.id+"/1"] != 0 {
				t.Fatal("invalid primary SDK evidence released a dependent", out, err, f.calls)
			}
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			for _, raw := range value.Obj(manifest["entries"]) {
				entry := value.Obj(raw)
				saved, err := store.Saved(entry)
				proof := value.Obj(saved["native_execution"])
				if err != nil || saved["status"] == "complete" || proof["requested_status"] != "complete" || !strings.HasPrefix(value.String(value.Obj(proof["diagnostic"])["code"]), "sdk_") || value.Obj(entry["go_completion"])["outcome"] == "complete" || len(value.List(entry["attempts"])) != 1 {
					t.Fatal("invalid initial evidence became successful or lost history", entry, err)
				}
			}
		})
	}
}

func TestRehashedPrimarySDKReceiptRejectedBeforeReuseAndTerminalReconciliation(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"text", "cost task", "opaque downgrade", "legacy downgrade", "unsupported marker", "authority", "supported legacy SDK", "legacy missing authority"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			f, store, run := primaryReceiptFixture(t, "")
			if out, err := run(ctx); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			manifest, err := store.Read()
			if err != nil {
				t.Fatal(err)
			}
			var key string
			var entry value.Map
			for k, raw := range value.Obj(manifest["entries"]) {
				e := value.Obj(raw)
				if strings.HasSuffix(value.String(value.Obj(value.Obj(e["components"])["task"])["id"]), "/0") {
					key, entry = k, e
				}
			}
			saved, err := store.Saved(entry)
			if err != nil {
				t.Fatal(err)
			}
			originalRef := value.Clone(entry["result"])
			native := value.Obj(saved["native_execution"])
			raw, err := base64.StdEncoding.Strict().DecodeString(value.String(native["evidence"]))
			if err != nil {
				t.Fatal(err)
			}
			observed, err := value.Object(raw)
			if err != nil {
				t.Fatal(err)
			}
			invocation := value.Obj(observed["invocation"])
			switch damage {
			case "text":
				value.Obj(invocation["receipt"])["text"] = "foreign bytes"
			case "cost task":
				value.Obj(value.Obj(invocation["receipt"])["cost"])["taskId"] = tasks.ID()
			case "opaque downgrade":
				invocation["receipt"] = "opaque terminal"
			case "legacy downgrade":
				delete(observed, "sdk_result")
				invocation["receipt"] = "opaque terminal"
			case "unsupported marker":
				observed["sdk_result"] = 99
			case "supported legacy SDK", "legacy missing authority":
				delete(observed, "sdk_result")
				delete(invocation, "native_result")
				if damage == "legacy missing authority" {
					if err := os.Remove(filepath.Join(filepath.Dir(store.Root), "native-results", value.String(value.Obj(invocation["receipt"])["taskId"])+".json")); err != nil {
						t.Fatal(err)
					}
				}
			case "authority":
				value.Obj(invocation["native_result"])["assignment"] = "foreign"
			}
			raw, _ = value.Canonical(observed)
			native["evidence"] = base64.StdEncoding.EncodeToString(raw)
			hash := value.MustDigest(saved)
			if err = storage.Write(filepath.Join(store.Root, "results", hash+".json"), saved); err != nil {
				t.Fatal(err)
			}
			ref := value.Map{"file": hash + ".json", "hash": hash, "fingerprint": saved["fingerprint"]}
			entry["result"] = ref
			value.Obj(entry["go_completion"])["primary"] = hash
			if err = storage.Write(store.Manifest(), manifest); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(store.Manifest())
			if damage == "supported legacy SDK" {
				if err := store.ValidateOriginal(key, ref); err != nil {
					t.Fatal("supported legacy SDK lost exact authority validation", err)
				}
				if _, _, err := store.TerminalAttempt(key, value.String(saved["claim"])); err != nil {
					t.Fatal("supported legacy SDK terminal evidence rejected", err)
				}
				captured := tasks.Capture{Key: key, Subject: store.Subject, Components: value.Obj(entry["components"]), Fingerprint: value.String(saved["fingerprint"]), Cacheable: true, Checklist: tasks.CompletionChecklist()}
				if result, err := store.Start(ctx, captured, tasks.StartOptions{Run: f.id, Cycle: f.id}); err != nil || result["action"] != "reuse" {
					t.Fatal("supported legacy SDK did not reuse its original", result, err)
				}
				after, _ := os.ReadFile(store.Manifest())
				if string(before) != string(after) {
					t.Fatal("legacy validation rewrote original history")
				}
				return
			}
			if err = store.ValidateOriginal(key, ref); err == nil || !strings.Contains(err.Error(), "native evidence") {
				t.Fatal("rehashed corrupt primary passed original validation")
			}
			if _, _, err = store.TerminalAttempt(key, value.String(saved["claim"])); err == nil || !strings.Contains(err.Error(), "native evidence") {
				t.Fatal("rehashed corrupt primary passed terminal reconciliation")
			}
			captured := tasks.Capture{Key: key, Subject: store.Subject, Components: value.Obj(entry["components"]), Fingerprint: value.String(saved["fingerprint"]), Cacheable: true, Checklist: tasks.CompletionChecklist()}
			if _, err = store.Start(ctx, captured, tasks.StartOptions{Run: f.id, Cycle: tasks.ID(), Fresh: true}); err == nil {
				t.Fatal("corrupt completed evidence admitted a replacement claim")
			}
			after, _ := os.ReadFile(store.Manifest())
			if string(before) != string(after) || f.calls[f.id+"/0"] != 1 || f.calls[f.id+"/1"] != 1 {
				t.Fatal("corrupt evidence reset allowances/history or replayed work", f.calls)
			}
			historical := value.Map{"key": key, "result": originalRef}
			if original, err := store.Saved(historical); err != nil || original["status"] != "complete" {
				t.Fatal("original immutable artifact changed", original, err)
			}
		})
	}
}
