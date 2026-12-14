package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func refreshFixture(t *testing.T) *lifecycleFixture {
	t.Helper()
	f := newLifecycleFixture(t)
	f.finishBlocked = true
	for _, name := range []string{"a.go", "b.go"} {
		if err := storage.Atomic(filepath.Join(f.directory, name), []byte("original")); err != nil {
			t.Fatal(err)
		}
	}
	f.requestOverride = func(r Request) Request {
		r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-code-simplify", "role": "reviewer"}, value.Map{"skill": "dk-workflows:dk-plain-english", "role": "verifier"}, value.Map{"skill": "dk-workflows:dk-asd-ste100", "role": "verifier"}}
		r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}, "2": []any{"0"}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{"a.go"}, "inputs": []any{}}, "1": value.Map{"paths": []any{"b.go"}, "inputs": []any{}}, "2": value.Map{"paths": []any{}, "inputs": []any{}}}}
		return r
	}
	f.configure = func(e *Engine, m *ManagedWorker) {
		base := m.Worker
		m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			out, err := base.Execute(ctx, r)
			if r.ID == f.id+"/0" {
				source, readErr := os.ReadFile(filepath.Join(f.directory, "a.go"))
				if readErr != nil {
					return out, readErr
				}
				out.Report["source_revision"] = string(source)
				out.Original, _ = value.Canonical(out.Report)
				out.NativeReceipt["text"] = string(out.Original)
			}
			return out, err
		})
	}
	return f
}
func TestTargetedRefreshRechecksChangedWorkAndDependentsOnly(t *testing.T) {
	t.Parallel()
	f := refreshFixture(t)
	out, err := f.run(tasks.Continuation{})
	if err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	before, _ := f.store.Read()
	if err := storage.Atomic(filepath.Join(f.directory, "a.go"), []byte("changed")); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	out, err = f.run(tasks.Continuation{})
	if err == nil || out.Complete || !lifecycleTasks(t, out)[1].Reused {
		t.Fatal("movement without authorization ran work or lost independent reuse", out, err)
	}
	f.reopen(t)
	out, err = f.run(tasks.Continuation{Retry: true})
	if err != nil || !out.Complete || f.counts[f.id+"/0"] != 2 || f.counts[f.id+"/1"] != 1 || f.counts[f.id+"/2"] != 2 {
		t.Fatal("targeted refresh repeated siblings or omitted descendants", out, err, f.counts)
	}
	after, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	budget, err := tasks.ReviewBudget(value.Obj(value.Obj(after["runs"])[f.id]))
	if err != nil || value.Int(budget["used"]) != 2 {
		t.Fatal("refresh did not share a retained charged cycle", budget, err)
	}
	for key, raw := range value.Obj(before["entries"]) {
		old := value.Obj(raw)
		now := value.Obj(value.Obj(after["entries"])[key])
		if !value.Equal(old["result"], now["result"]) {
			attempts := value.List(now["attempts"])
			if len(attempts) != 2 || value.Obj(attempts[0])["capture"] == nil || value.Obj(attempts[0])["acceptance"] == nil {
				t.Fatal("refresh lost original capture/acceptance history", now)
			}
			saved, err := f.store.Saved(old)
			if err != nil || saved["status"] != "complete" {
				t.Fatal("overwrote immutable primary", saved, err)
			}
		} else if !value.Equal(old, now) {
			t.Fatal("unchanged sibling history changed")
		}
	}
	// A second movement consumes another cycle rather than resetting either wave.
	if err := storage.Atomic(filepath.Join(f.directory, "a.go"), []byte("changed again")); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	out, err = f.run(tasks.Continuation{Retry: true})
	if err != nil || !out.Complete || f.counts[f.id+"/1"] != 1 {
		t.Fatal(out, err, f.counts)
	}
	latest, _ := f.store.Read()
	budget, _ = tasks.ReviewBudget(value.Obj(value.Obj(latest["runs"])[f.id]))
	if value.Int(budget["used"]) != 3 {
		t.Fatal("new movement reused old cycle authority", budget)
	}
}
func TestTargetedRefreshPreservesReservedIdentityAcrossPreAdmissionCrash(t *testing.T) {
	t.Parallel()
	f := refreshFixture(t)
	if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	manifest, _ := f.store.Read()
	controlPath := filepath.Join(f.control.Root, "control.json")
	control, _ := storage.Read(controlPath)
	row := value.Obj(value.Obj(control["tasks"])[f.id+"/0"])
	key := value.String(value.Obj(row["consumed"])["managed_key"])
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	original := tasks.Capture{Key: key, Subject: f.store.Subject, Components: value.Obj(entry["components"]), Fingerprint: value.MustDigest(entry["components"])}
	snapshot, err := f.store.CapturedAssignment(original)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := value.Canonical(snapshot["request"])
	var request Request
	if err = json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	if err = storage.Atomic(filepath.Join(f.directory, "a.go"), []byte("changed")); err != nil {
		t.Fatal(err)
	}
	spec, err := f.spec(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	captured, err := tasks.CaptureSpec(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.control.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = f.control.Admit(context.Background(), value.String(control["identity"])); err != nil {
		t.Fatal(err)
	}
	retry := tasks.WithContinuation(context.Background(), tasks.Continuation{Retry: true})
	cycle, err := f.control.RefreshCycle(retry, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.ValidateRefresh(captured, cycle); err != nil {
		t.Fatal(err)
	}
	consumed := value.Clone(value.Obj(row["consumed"])).(value.Map)
	consumed["fingerprint"] = captured.Fingerprint
	before, err := f.store.AdmissionReference(key)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.control.BeginRefresh(retry, request.ID, value.String(row["identity"]), row, consumed, before, cycle, -1); err != nil {
		t.Fatal(err)
	}
	// Fresh continuation has no new retry authorization: the exact admitted stage
	// must finish its saved authorization and retain its shared reserved identity.
	f.reopen(t)
	out, err := f.run(tasks.Continuation{})
	if err == nil || !lifecycleTasks(t, out)[0].Complete || f.counts[f.id+"/0"] != 2 {
		t.Fatal("admitted stage did not retain its original authorization", out, err, f.counts)
	}
	// A newly stale descendant has not been admitted yet; explicit retry may
	// join the same durable cycle without repeating its completed predecessor.
	f.reopen(t)
	out, err = f.run(tasks.Continuation{Retry: true})
	if err != nil || !out.Complete || f.counts[f.id+"/0"] != 2 {
		t.Fatal("pre-admission refresh could not finish its retained cycle", out, err, f.counts)
	}
	after, _ := storage.Read(controlPath)
	if after["refresh_cycle"] != cycle {
		t.Fatal("crash minted another cycle", after)
	}
	m, _ := f.store.Read()
	budget, _ := tasks.ReviewBudget(value.Obj(value.Obj(m["runs"])[f.id]))
	if value.Int(budget["used"]) != 2 {
		t.Fatal("crash renewed or double charged cycle", budget)
	}
}
func TestTargetedRefreshCannotResetBudgetsOrChangeRuntime(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"exhausted cycles", "runtime contract"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := refreshFixture(t)
			configure := f.configure
			f.configure = func(e *Engine, m *ManagedWorker) {
				configure(e, m)
				if mode == "exhausted cycles" {
					m.Start.Limits = value.Map{"review_cycles": 1}
				}
			}
			if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			before, _ := f.store.Read()
			if mode == "runtime contract" {
				f.contract = "replacement runtime contract"
			} else {
				if err := storage.Atomic(filepath.Join(f.directory, "a.go"), []byte("changed")); err != nil {
					t.Fatal(err)
				}
			}
			f.reopen(t)
			out, err := f.run(tasks.Continuation{Retry: true})
			if err == nil || out.Complete || f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 || f.counts[f.id+"/2"] != 1 {
				t.Fatal("refresh bypassed runtime/allowance boundary", out, err, f.counts)
			}
			after, _ := f.store.Read()
			if !value.Equal(before["runs"], after["runs"]) {
				t.Fatal("failed refresh reset or spent allowance", before["runs"], after["runs"])
			}
		})
	}
}
func TestTargetedSDKRefreshUsesRetainedLocalRetryAndReusesSibling(t *testing.T) {
	t.Parallel()
	f := newNativeContinuationFixture(t)
	f.completeAll = true
	for _, name := range []string{"a.go", "b.go"} {
		if err := storage.Atomic(filepath.Join(f.directory, name), []byte("original")); err != nil {
			t.Fatal(err)
		}
	}
	run := func(retry bool) (Outcome, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		worker := f.worker()
		e := Engine{Config: f.loader, Lifecycle: f.control, Worker: worker, Freshness: func(ctx context.Context, r Request) (tasks.Capture, error) {
			return worker.continuationCapture(ctx, r, "fixed-sdk-refresh-runtime", filepath.Join(f.runtime, ".universal-runtime"))
		}}
		r := f.request()
		r.Inputs = value.Map{"task_dependencies": value.Map{"1": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{"a.go"}, "inputs": []any{}}, "1": value.Map{"paths": []any{"b.go"}, "inputs": []any{}}}}
		return e.Execute(tasks.WithContinuation(ctx, tasks.Continuation{Retry: retry}), r)
	}
	if out, err := run(false); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	for n := 0; n < 2; n++ {
		if err := storage.Atomic(filepath.Join(f.directory, "a.go"), []byte(strings.Repeat("changed", n+1))); err != nil {
			t.Fatal(err)
		}
		if err := f.control.Resume(context.Background()); err != nil {
			t.Fatal(err)
		}
		out, err := run(true)
		if n == 0 {
			if err != nil || !out.Complete || f.calls[f.id+"/0"] != 2 || f.calls[f.id+"/1"] != 1 {
				t.Fatal(out, err, f.calls)
			}
		} else if err == nil || out.Complete || f.calls[f.id+"/0"] != 2 {
			t.Fatal("source movement reset local retry allowance", out, err, f.calls)
		}
	}
}

func TestTargetedRefreshRetiresOnlyUnsubmittedPendingCompletion(t *testing.T) {
	t.Parallel()
	f := refreshFixture(t)
	configure := f.configure
	missing := true
	checks := 0
	f.configure = func(e *Engine, m *ManagedWorker) {
		configure(e, m)
		base := m.Worker
		m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			if r.Inputs["completion_only"] == true {
				checks++
			}
			out, err := base.Execute(ctx, r)
			if missing && r.ID == f.id+"/0" {
				delete(out.Report, "checklist")
				out.Original, _ = value.Canonical(out.Report)
				out.NativeReceipt["text"] = string(out.Original)
			}
			return out, err
		})
	}
	if out, err := f.run(tasks.Continuation{}); err == nil || out.Complete || f.counts[f.id+"/2"] != 0 {
		t.Fatal(out, err)
	}
	missing = false
	if err := storage.Atomic(filepath.Join(f.directory, "a.go"), []byte("changed pending source")); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	out, err := f.run(tasks.Continuation{Retry: true})
	if err != nil || !out.Complete || checks != 0 || f.counts[f.id+"/0"] != 2 || f.counts[f.id+"/1"] != 1 || f.counts[f.id+"/2"] != 1 {
		t.Fatal("refresh repeated obsolete checking, siblings, or skipped dependent", out, err, f.counts, checks)
	}
	m, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range value.Obj(m["entries"]) {
		entry := value.Obj(raw)
		if len(value.List(entry["attempts"])) == 2 && value.Obj(value.List(entry["attempts"])[0])["acceptance"] == nil {
			t.Fatal("obsolete unsubmitted acceptance was discarded")
		}
	}
}
func TestTargetedRefreshNeverReplaysUncertainCompletionAfterSourceChange(t *testing.T) {
	t.Parallel()
	f := refreshFixture(t)
	configure := f.configure
	checks := 0
	f.configure = func(e *Engine, m *ManagedWorker) {
		configure(e, m)
		base := m.Worker
		m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
			if r.Inputs["completion_only"] == true {
				checks++
				return Outcome{Accepted: true}, errors.New("uncertain accepted check")
			}
			out, err := base.Execute(ctx, r)
			if r.ID == f.id+"/0" {
				delete(out.Report, "checklist")
				out.Original, _ = value.Canonical(out.Report)
				out.NativeReceipt["text"] = string(out.Original)
			}
			return out, err
		})
	}
	_, _ = f.run(tasks.Continuation{})
	f.reopen(t)
	_, _ = f.run(tasks.Continuation{})
	before, err := f.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Atomic(filepath.Join(f.directory, "a.go"), []byte("changed uncertain source")); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	out, err := f.run(tasks.Continuation{Retry: true})
	if err == nil || out.Complete || checks != 1 || f.counts[f.id+"/0"] != 1 {
		t.Fatal("semantic movement authorized uncertain replay", out, err, checks, f.counts)
	}
	after, err := f.store.Read()
	if err != nil || !value.Equal(before["runs"], after["runs"]) {
		t.Fatal("uncertainty reset allowances", err)
	}
}

func TestTargetedRefreshRetainsCompletionSubmissionAllowance(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{"successful replacement", "failed replacement", "interrupted replacement"} {
		t.Run(disposition, func(t *testing.T) {
			t.Parallel()
			f := refreshFixture(t)
			configure := f.configure
			checks := 0
			failNext := false
			f.configure = func(e *Engine, m *ManagedWorker) {
				configure(e, m)
				base := m.Worker
				m.Worker = workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
					out, err := base.Execute(ctx, r)
					if r.Inputs["completion_only"] == true {
						checks++
					} else if r.ID == f.id+"/0" {
						delete(out.Report, "checklist")
						out.Original, _ = value.Canonical(out.Report)
						out.NativeReceipt["text"] = string(out.Original)
						if failNext {
							failNext = false
							if disposition == "interrupted replacement" {
								out.Accepted, out.NativeReceipt = true, nil
								return out, context.Canceled
							}
							return out, errors.New("terminal refresh failure")
						}
					}
					return recordCompletionFixture(t, f.loc, r, out), err
				})
			}
			for wave := 0; wave < 3; wave++ {
				if wave > 0 {
					if err := storage.Atomic(filepath.Join(f.directory, "a.go"), []byte(strings.Repeat("changed", wave))); err != nil {
						t.Fatal(err)
					}
					f.reopen(t)
				}
				if out, err := f.run(tasks.Continuation{Retry: wave > 0}); err == nil || out.Complete {
					t.Fatal("primary without checklist completed", wave, out, err)
				}
				f.reopen(t)
				if out, err := f.run(tasks.Continuation{Retry: wave > 0}); err != nil || !out.Complete || checks != wave+1 {
					t.Fatal("remaining check allowance did not survive refresh", wave, out, err, checks)
				}
			}
			failNext = disposition != "successful replacement"
			if err := storage.Atomic(filepath.Join(f.directory, "a.go"), []byte("fourth changed source")); err != nil {
				t.Fatal(err)
			}
			f.reopen(t)
			if out, err := f.run(tasks.Continuation{Retry: true}); err == nil || out.Complete {
				t.Fatal("fourth primary without checklist completed", out, err)
			}
			f.reopen(t)
			if out, err := f.run(tasks.Continuation{Retry: disposition == "failed replacement"}); err == nil || out.Complete || checks != 3 || f.counts[f.id+"/1"] != 1 {
				t.Fatal("source changes renewed completion submissions or reran sibling", out, err, checks, f.counts)
			}
			if disposition == "interrupted replacement" && f.counts[f.id+"/0"] != 4 {
				t.Fatal("interrupted refresh replayed without reconciliation", f.counts)
			}
		})
	}
}

func TestTargetedSDKRefreshBackendFailureHasLocalDeadline(t *testing.T) {
	t.Parallel()
	f := newNativeContinuationFixture(t)
	worker := f.worker()
	called := make(chan struct{})
	worker.Backend = leafBackend(func(ctx context.Context, _ agents.Request) (agents.Response, error) {
		close(called)
		<-ctx.Done()
		return agents.Response{}, ctx.Err()
	})
	e := Engine{Config: f.loader, Lifecycle: f.control, Worker: worker, Freshness: func(ctx context.Context, r Request) (tasks.Capture, error) {
		return worker.continuationCapture(ctx, r, "fixed-sdk-refresh-runtime", filepath.Join(f.runtime, ".universal-runtime"))
	}}
	r := f.request()
	r.Invocation.Options["tasks"] = []any{value.Map{"skill": "dk-workflows:dk-commit-message"}}
	r.Inputs = value.Map{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	started := time.Now()
	out, err := e.Execute(tasks.WithContinuation(ctx, tasks.Continuation{}), r)
	select {
	case <-called:
	default:
		t.Fatal("failure fixture never reached SDK backend", out, err)
	}
	if err == nil || out.Complete || time.Since(started) > 3*time.Second {
		t.Fatal("SDK backend failure did not terminate within the local bound", out, err, time.Since(started))
	}
}

func TestTargetedSDKRefreshRuntimeByteMovementBlocksReassessment(t *testing.T) {
	t.Parallel()
	f := newNativeContinuationFixture(t)
	f.completeAll = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if out, err := f.runContext(ctx); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	before := map[string]int{}
	for k, n := range f.calls {
		before[k] = n
	}
	if err := storage.Atomic(filepath.Join(f.runtime, ".universal-runtime"), []byte("changed SDK fixture runtime bytes\n")); err != nil {
		t.Fatal(err)
	}
	if err := f.control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := f.runContext(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}))
	if err == nil || out.Complete || !value.Equal(before, f.calls) {
		t.Fatal("runtime-byte movement reused evidence or authorized another launch", out, err, before, f.calls)
	}
}

func TestTargetedManagedFixtureRuntimeBytesBlockReassessment(t *testing.T) {
	t.Parallel()
	f := refreshFixture(t)
	if out, err := f.run(tasks.Continuation{}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	if err := storage.Atomic(f.runtime, []byte("changed managed fixture runtime bytes\n")); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	out, err := f.run(tasks.Continuation{Retry: true})
	if err == nil || out.Complete || f.counts[f.id+"/0"] != 1 || f.counts[f.id+"/1"] != 1 || f.counts[f.id+"/2"] != 1 {
		t.Fatal("runtime-byte movement reused or reassessed prior evidence", out, err, f.counts)
	}
}
