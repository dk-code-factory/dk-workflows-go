package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func testManager(t *testing.T, runner Runner) *Manager {
	t.Helper()
	m, err := New(context.Background(), storage.Locations{Home: t.TempDir()}, runner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := m.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return m
}
func inputFixture(t *testing.T) Input {
	t.Helper()
	return Input{Skill: "dk-workflows-go:dk-code-simplify", Request: "original instruction", Directory: t.TempDir(), Options: value.Map{}, Inputs: value.Map{"marker": "original"}}
}
func waitTerminal(t *testing.T, m *Manager, id string) value.Map {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	r, err := m.Wait(ctx, id, 15*time.Second)
	if err != nil || !terminal(value.String(r["state"])) {
		t.Fatalf("run did not terminate: %v %v", r, err)
	}
	return r
}

func TestFIFOImmutableInputWaitOnlyCancellationAndRetainedResults(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var requests []string
	m := testManager(t, func(ctx context.Context, id string, in Input) (value.Map, error) {
		mu.Lock()
		requests = append(requests, in.Request)
		n := len(requests)
		mu.Unlock()
		if n == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if in.Skill != "dk-workflows:dk-code-simplify" || in.Inputs["marker"] != "original" {
			return nil, errors.New("accepted input changed")
		}
		return value.Map{"complete": true, "request": in.Request}, nil
	})
	in := inputFixture(t)
	first, err := m.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	in.Request = "second"
	second, err := m.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	in.Inputs["marker"] = "mutated"
	if first["id"] == second["id"] {
		t.Fatal("distinct runs share id")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = m.Wait(ctx, value.String(first["id"]), time.Second); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	status, err := m.Status(value.String(first["id"]))
	if err != nil || status["state"] != "running" {
		t.Fatal(status, err)
	}
	if _, present := status["request"]; present {
		t.Fatal("status repeats original prompt")
	}
	close(release)
	for _, row := range []value.Map{first, second} {
		id := value.String(row["id"])
		terminal := waitTerminal(t, m, id)
		repeated, err := m.Status(id)
		if err != nil || terminal["state"] != "succeeded" || !reflect.DeepEqual(terminal, repeated) {
			t.Fatal(terminal, repeated, err)
		}
		info, err := os.Stat(filepath.Join(m.root, id, "run.json"))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("retained run not private", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(requests, []string{"original instruction", "second"}) {
		t.Fatal(requests)
	}
}

func TestShutdownPreservesDurablyCompletedWorkflow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	committed := make(chan error, 1)
	var m *Manager
	m = testManager(t, func(ctx context.Context, id string, in Input) (value.Map, error) {
		control, err := tasks.OpenWorkflow(m.locations, id, in.Directory)
		if err == nil {
			err = control.Admit(ctx, "original")
		}
		if err == nil {
			err = control.FinishRun(ctx, "succeeded", []byte(`{"complete":true}`))
		}
		committed <- err
		<-ctx.Done()
		return value.Map{"complete": true}, err
	})
	row, err := m.Start(ctx, inputFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if err = <-committed; err != nil {
		t.Fatal(err)
	}
	if err = m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := m.Status(value.String(row["id"]))
	if err != nil || status["state"] != "succeeded" || status["error"] != nil {
		t.Fatal(status, err)
	}
}

func TestQueuedCancellationAndServerClosePreserveAcceptedWork(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	var calls int
	m := testManager(t, func(ctx context.Context, _ string, _ Input) (value.Map, error) {
		calls++
		close(started)
		<-ctx.Done()
		return value.Map{"complete": false, "retained_receipt": "fixture"}, ctx.Err()
	})
	first, err := m.Start(context.Background(), inputFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	<-started
	second, err := m.Start(context.Background(), inputFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	canceled, err := m.Cancel(value.String(second["id"]))
	if err != nil || canceled["state"] != "canceled" {
		t.Fatal(canceled, err)
	}
	if _, err = m.Cancel(value.String(first["id"])); err != nil {
		t.Fatal(err)
	}
	if r := waitTerminal(t, m, value.String(first["id"])); r["state"] != "canceled" || value.Obj(r["result"])["retained_receipt"] != "fixture" {
		t.Fatal(r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err = m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("canceled queued work executed: %d", calls)
	}
	if _, err = m.Start(context.Background(), inputFixture(t)); err == nil {
		t.Fatal("closed server accepted work")
	}
}

func TestInterruptedRunsNeverReplayAndLiveForeignOwnerIsRetained(t *testing.T) {
	t.Parallel()
	var calls int
	m := testManager(t, func(context.Context, string, Input) (value.Map, error) {
		calls++
		return value.Map{"complete": true}, nil
	})
	id := tasks.ID()
	r := record{Schema: 1, ID: id, Input: inputFixture(t), State: "running", Created: time.Now().UTC(), Updated: time.Now().UTC()}
	path := filepath.Join(m.root, id, "run.json")
	if err := storage.Write(path, r); err != nil {
		t.Fatal(err)
	}
	unlock, err := storage.TryLock(filepath.Join(m.root, id, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	live, err := m.Status(id)
	if err != nil || live["state"] != "running" {
		t.Fatal(live, err)
	}
	if _, err = m.Cancel(id); err == nil {
		t.Fatal("foreign live run canceled")
	}
	unlock()
	interrupted, err := m.Status(id)
	if err != nil || interrupted["state"] != "interrupted" || calls != 0 {
		t.Fatal(interrupted, err, calls)
	}
	if _, err = m.Status("../auth.json"); err == nil {
		t.Fatal("run id traversal admitted")
	}
	if err = storage.Atomic(path, []byte(`{"schema":99,"private":"retain"}`)); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if _, err = m.Status(id); err == nil {
		t.Fatal("unknown run schema admitted")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("damaged history reset")
	}
}

func TestIncompleteWorkInvalidAdmissionAndAliases(t *testing.T) {
	t.Parallel()
	m := testManager(t, func(context.Context, string, Input) (value.Map, error) { return value.Map{"complete": false}, nil })
	in := inputFixture(t)
	row, err := m.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if r := waitTerminal(t, m, value.String(row["id"])); r["state"] != "failed" {
		t.Fatal(r)
	}
	for _, change := range []func(*Input){
		func(i *Input) { i.Skill = "unknown:workflow" },
		func(i *Input) { i.Directory = "relative" },
		func(i *Input) { i.PR = "https://github.com/o/r/pull/1?token=secret" },
		func(i *Input) { i.Request = "https://github.com/o/r/pull/1 https://github.com/o/r/pull/2" },
		func(i *Input) { i.Skill = "dk-workflows:dk-config"; i.Request = "change configuration" },
	} {
		bad := inputFixture(t)
		change(&bad)
		if _, err = m.Start(context.Background(), bad); err == nil {
			t.Fatal("invalid admission accepted", bad.Skill)
		}
	}
	aliased := inputFixture(t)
	aliased.Request = "inspect https://github.com/o/r/pull/1"
	normalized, err := normalize(aliased)
	if err != nil || normalized.PR != "https://github.com/o/r/pull/1" {
		t.Fatal(normalized, err)
	}
	rows, err := m.List(in.Directory)
	if err != nil || len(rows) != 1 || rows[0]["result"] != nil {
		t.Fatal(rows, err)
	}
}

func TestPersistenceFailureRetainsUnknownOutcome(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	finish := make(chan struct{})
	m := testManager(t, func(ctx context.Context, _ string, _ Input) (value.Map, error) {
		close(started)
		select {
		case <-finish:
		case <-ctx.Done():
		}
		return value.Map{"complete": true}, nil
	})
	r, err := m.Start(context.Background(), inputFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	<-started
	id := value.String(r["id"])
	path := filepath.Join(m.root, id, "run.json")
	if err = os.Rename(path, path+".retained"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	close(finish)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err = m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Status(id); err == nil {
		t.Fatal("failed persistence reported success")
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(path+".retained", path); err != nil {
		t.Fatal(err)
	}
	status, err := m.Status(id)
	if err != nil || status["state"] != "interrupted" || !strings.Contains(value.String(status["error"]), "receipts") {
		t.Fatal(status, err)
	}
}

func TestResumeSameRequestAcrossServersAndRepeatedCalls(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	ctx := context.Background()
	started := make(chan struct{})
	release := make(chan struct{})
	calls := 0
	runner := func(ctx context.Context, id string, in Input) (value.Map, error) {
		calls++
		if in.Request != "original instruction" || in.Inputs["marker"] != "original" {
			t.Error("accepted instruction changed")
		}
		if calls == 1 {
			return value.Map{"complete": false}, errors.New("blocked fixture")
		}
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return value.Map{"complete": true, "original_request_id": id}, nil
	}
	first, err := New(ctx, loc, runner)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := func(m *Manager) {
		t.Cleanup(func() {
			closing, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := m.Close(closing); err != nil {
				t.Error(err)
			}
		})
	}
	cleanup(first)
	row, err := first.Start(ctx, inputFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(row["id"])
	if result := waitTerminal(t, first, id); result["state"] != "failed" {
		t.Fatal(result)
	}
	if err = first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := New(ctx, loc, runner)
	if err != nil {
		t.Fatal(err)
	}
	cleanup(second)
	row, err = second.Resume(ctx, id, tasks.Continuation{Retry: true})
	if err != nil || row["id"] != id {
		t.Fatal(row, err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("resumed runner did not start within 5 seconds")
	}
	foreign, err := New(ctx, loc, runner)
	if err != nil {
		t.Fatal(err)
	}
	cleanup(foreign)
	if _, err = foreign.Resume(ctx, id, tasks.Continuation{Retry: true}); err == nil {
		t.Fatal("foreign duplicate resume admitted")
	}
	for i := 0; i < 3; i++ {
		if _, err = second.Resume(ctx, id, tasks.Continuation{Retry: true}); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	if result := waitTerminal(t, second, id); result["state"] != "succeeded" || value.Obj(result["result"])["original_request_id"] != id {
		t.Fatal(result)
	}
	for i := 0; i < 3; i++ {
		if result, err := second.Resume(ctx, id, tasks.Continuation{Retry: true}); err != nil || result["state"] != "succeeded" {
			t.Fatal(result, err)
		}
	}
	if calls != 2 {
		t.Fatal("resume duplicated work", calls)
	}
}

func TestResumeReconcilesTerminalGapAndRejectsMissingCheckpoints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	calls := 0
	m := testManager(t, func(context.Context, string, Input) (value.Map, error) {
		calls++
		return value.Map{"complete": true}, nil
	})
	id := tasks.ID()
	in := inputFixture(t)
	r := record{Schema: 1, Lifecycle: 1, ID: id, Input: in, State: "running", Created: time.Now().UTC()}
	path := filepath.Join(m.root, id, "run.json")
	// Every real Start retains this ownership file before saving an envelope.
	// Preserve that shape while simulating lost lifecycle checkpoints below.
	unlock, err := storage.TryLock(filepath.Join(m.root, id, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := storage.Write(path, r); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Resume(ctx, id, tasks.Continuation{}); err == nil {
		t.Fatal("missing checkpoints replayed")
	}
	w, _ := tasks.OpenWorkflow(m.locations, id, in.Directory)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.CreateWorkflow(ctx, m.locations, id, in.Directory); err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, r); err != nil {
		t.Fatal(err)
	}
	if err := w.Admit(ctx, "request"); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"id":"original","complete":true,"report":{"original":"retained"}}`)
	if err := w.FinishRun(ctx, "succeeded", raw); err != nil {
		t.Fatal(err)
	}
	result, err := m.Resume(ctx, id, tasks.Continuation{})
	if err != nil || result["state"] != "succeeded" || value.Obj(value.Obj(result["result"])["report"])["original"] != "retained" || calls != 0 {
		t.Fatal(result, err, calls)
	}
}

func TestCancelWithLostControlStopsOwnerWithoutRecreatingHistory(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing", "damaged"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ready := make(chan string, 1)
			stopped := make(chan struct{})
			calls := 0
			var control *tasks.Workflow
			m := testManager(t, func(context.Context, string, Input) (value.Map, error) {
				return nil, errors.New("runner not installed")
			})
			// The fixture owns the manager's real locations and lifecycle, as its CLI does.
			m.runner = func(ctx context.Context, id string, in Input) (value.Map, error) {
				calls++
				var err error
				control, err = tasks.OpenWorkflow(m.locations, id, in.Directory)
				if err != nil {
					return nil, err
				}
				if err = control.Admit(ctx, "original-request-permissions"); err != nil {
					return nil, err
				}
				if _, err = control.Begin(ctx, id+"/0", "immutable-sibling", true, 1); err != nil {
					return nil, err
				}
				if err = control.Finish(ctx, id+"/0", []byte(`{"complete":false}`), false, false); err != nil {
					return nil, err
				}
				if _, err = control.Begin(tasks.WithContinuation(ctx, tasks.Continuation{Retry: true}), id+"/0", "immutable-sibling", true, 1); err != nil {
					return nil, err
				}
				if err = control.Finish(ctx, id+"/0", []byte(`{"complete":true,"evidence":"original-native-receipt"}`), true, false); err != nil {
					return nil, err
				}
				if _, err = control.Begin(ctx, id+"/1", "active-native", true, 1); err != nil {
					return nil, err
				}
				ready <- id
				<-ctx.Done()
				close(stopped)
				// A late teardown write must also refuse to manufacture replacement history.
				err = control.FinishRun(context.Background(), "interrupted", []byte(`{"complete":false}`))
				return value.Map{"complete": false, "unresolved_effect": "active-native"}, errors.Join(ctx.Err(), err)
			}
			row, err := m.Start(context.Background(), inputFixture(t))
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(row["id"])
			select {
			case <-ready:
			case <-time.After(5 * time.Second):
				t.Fatal("retained sibling fixture did not reach active task")
			}
			path := filepath.Join(control.Root, "control.json")
			history, err := storage.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			sibling := value.Obj(value.Obj(history["tasks"])[id+"/0"])
			if sibling["state"] != "succeeded" || value.Int(sibling["retries"]) != 1 || value.Int(sibling["retry_limit"]) != 1 {
				t.Fatal("fixture lacks consumed retry evidence", sibling)
			}
			original := value.Obj(sibling["result"])
			if mode == "missing" {
				err = os.Remove(path)
			} else {
				err = storage.Atomic(path, []byte(`{"schema":99}`))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = m.Cancel(id); err == nil {
				t.Fatal("control loss was hidden")
			}
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				t.Fatal("persistence failure left native work running")
			}
			if row = waitTerminal(t, m, id); row["state"] != "canceled" || value.Obj(row["result"])["unresolved_effect"] != "active-native" {
				t.Fatal(row)
			}
			if err = m.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			if mode == "missing" {
				if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("cancel/teardown recreated missing control", err)
				}
			} else {
				raw, err := os.ReadFile(path)
				if err != nil || string(raw) != `{"schema":99}` {
					t.Fatal("damaged history replaced", string(raw), err)
				}
			}
			if _, err = m.Resume(context.Background(), id, tasks.Continuation{Retry: true}); err == nil {
				t.Fatal("closed server resumed")
			}
			reopened, err := New(context.Background(), m.locations, func(context.Context, string, Input) (value.Map, error) {
				calls++
				return value.Map{"complete": true}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				closing, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := reopened.Close(closing); err != nil {
					t.Error(err)
				}
			})
			if _, err = reopened.Resume(context.Background(), id, tasks.Continuation{Retry: true}); err == nil {
				t.Fatal("lost task history replayed")
			}
			if calls != 1 {
				t.Fatal("native replay/reset", calls)
			}
			raw, err := os.ReadFile(filepath.Join(control.Root, "outcomes", value.String(original["file"])))
			if err != nil || value.Hash(raw) != original["hash"] {
				t.Fatal("original sibling evidence lost", err)
			}
		})
	}
}

func TestResumeActiveTerminalCICannotReturnHistoricalReadiness(t *testing.T) {
	t.Parallel()
	ready := make(chan string, 1)
	m := testManager(t, func(ctx context.Context, id string, _ Input) (value.Map, error) {
		ready <- id
		<-ctx.Done()
		return nil, ctx.Err()
	})
	row, err := m.Start(context.Background(), inputFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(row["id"])
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("owner did not start")
	}
	w, err := tasks.OpenWorkflow(m.locations, id, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err = w.Admit(ctx, "request"); err != nil {
		t.Fatal(err)
	}
	if _, err = w.BeginObservation(ctx, "ci", "ci-request", value.Map{"fingerprint": "", "live_check": "ci"}); err != nil {
		t.Fatal(err)
	}
	if err = w.Finish(ctx, "ci", []byte(`{"complete":true}`), true, false); err != nil {
		t.Fatal(err)
	}
	if err = w.FinishRun(ctx, "succeeded", []byte(`{"complete":true}`)); err != nil {
		t.Fatal(err)
	}
	// Pin the interval between the terminal envelope write and owner release.
	m.mu.Lock()
	j := m.active[id]
	j.mu.Lock()
	j.r.State, j.r.Result = "succeeded", value.Map{"complete": true}
	j.mu.Unlock()
	m.mu.Unlock()
	if _, err = m.Resume(ctx, id, tasks.Continuation{}); err == nil || !strings.Contains(err.Error(), "observe current CI") {
		t.Fatal("active terminal shortcut granted readiness", err)
	}
	j.cancel()
}

func TestReadinessDuringContinuationIsHistorical(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"queued", "running", "interrupted", "canceled", "failed", "blocked"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			original := value.Map{"complete": true, "report": value.Map{"ready": true, "readiness": value.Map{"receipt": value.Map{"head": "old"}}}}
			r := record{State: state, Input: Input{Development: &DevelopmentOptions{ManageReadiness: true}}, DevelopmentPR: &DevelopmentPR{}, Result: original}
			view := (&Manager{}).public(context.Background(), r, true)
			result := value.Obj(view["result"])
			report := value.Obj(result["report"])
			if result["complete"] != false || report["ready"] != nil || report["ready_at_completion"] != true || value.Obj(value.Obj(report["readiness"])["receipt"])["head"] != "old" {
				t.Fatal("prior readiness was not presented as history", view)
			}
			if original["complete"] != true || value.Obj(original["report"])["ready"] != true {
				t.Fatal("status changed retained result")
			}
		})
	}
}

func TestRetainedJSONNumbersPreserveNewPrecisionAndLegacyIdentity(t *testing.T) {
	t.Parallel()
	for _, precise := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy", true: "precise"}[precise], func(t *testing.T) {
			t.Parallel()
			in := inputFixture(t)
			in.Inputs = value.Map{"version": 1, "large": json.Number("9007199254740993")}
			version := 1
			if !precise {
				version = 0
				in.Inputs = value.Map{"version": float64(1), "large": float64(9007199254740992)}
			}
			original := record{Schema: 1, JSONNumbers: version, ID: tasks.ID(), Input: in, State: "succeeded"}
			b, err := value.Canonical(original)
			if err != nil {
				t.Fatal(err)
			}
			var restored record
			if err = decodeRecord(b, &restored); err != nil {
				t.Fatal(err)
			}
			if !value.Equal(original.Input, restored.Input) || !value.Equal(original.Input.Inputs, restored.Input.Inputs) {
				t.Fatal("retained numeric assignment identity changed", original.Input, restored.Input)
			}
			if precise && !value.Equal(restored.Input.Inputs["large"], json.Number("9007199254740993")) {
				t.Fatal("large original integer rounded", restored.Input.Inputs)
			}
		})
	}
	var rejected record
	if err := decodeRecord([]byte(`{"schema":1,"json_numbers":2}`), &rejected); err == nil {
		t.Fatal("newer number representation accepted")
	}
}

func TestRetainedRunRereadDoesNotMergeOptionalHistoricalFields(t *testing.T) {
	t.Parallel()
	original := record{Schema: 1, JSONNumbers: 1, ID: tasks.ID(), Input: inputFixture(t), State: "blocked", Result: value.Map{"complete": false, "report": value.Map{"implementation_prerequisite_verified": true}}, Error: "historical reason"}
	path := filepath.Join(t.TempDir(), "run.json")
	if err := storage.Write(path, original); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var observed record
	if err = decodeRecord(first, &observed); err != nil {
		t.Fatal(err)
	}
	newer := original
	newer.State = "failed"
	newer.Result = nil
	newer.Error = "damaged alternatives question collection"
	if err = storage.Write(path, newer); err != nil {
		t.Fatal(err)
	}
	latest, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Status reuses its local snapshot when the owner releases between the
	// initial read and lock acquisition. Omitted fields belong to latest only.
	if err = decodeRecord(latest, &observed); err != nil {
		t.Fatal(err)
	}
	if observed.Result != nil || observed.State != "failed" || observed.Error != newer.Error {
		t.Fatal("reread retained obsolete authority", observed.State, observed.Result)
	}
	if err = decodeRecord(first, &observed); err != nil || value.Obj(observed.Result["report"])["implementation_prerequisite_verified"] != true {
		t.Fatal("original historical result changed", err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != string(latest) {
		t.Fatal("inspection rewrote durable result", err)
	}
}

func TestCanceledQueueReleasesCapacityAndResumesAtTail(t *testing.T) {
	t.Parallel()
	started, release := make(chan struct{}), make(chan struct{})
	var calls []string
	m := testManager(t, func(ctx context.Context, id string, in Input) (value.Map, error) {
		calls = append(calls, id)
		if len(calls) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return value.Map{"complete": true}, nil
	})
	ctx := context.Background()
	in := inputFixture(t)
	start := func() string {
		t.Helper()
		row, err := m.Start(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return value.String(row["id"])
	}
	active := start()
	<-started
	before, waiting, after := start(), start(), start()
	for range 65 {
		id := start()
		if row, err := m.Cancel(id); err != nil || row["state"] != "canceled" {
			t.Fatal(row, err)
		}
	}
	if _, err := m.Cancel(waiting); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if row, err := m.Resume(ctx, waiting, tasks.Continuation{}); err != nil || row["state"] != "queued" {
			t.Fatal(row, err)
		}
	}
	close(release)
	if row := waitTerminal(t, m, waiting); row["state"] != "succeeded" {
		t.Fatal(row)
	}
	if err := m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, []string{active, before, after, waiting}) {
		t.Fatal("wrong execution order", calls)
	}
}

func TestInitialAssociationSaveFailureKeepsPreviousRecord(t *testing.T) {
	t.Parallel()
	m := &Manager{root: t.TempDir()}
	j := &job{r: record{ID: tasks.ID(), State: "running", Result: value.Map{"prior": true}}}
	linked := &DevelopmentPR{URL: "https://github.com/o/r/pull/1", Repository: "github.com/o/r"}
	initial := value.Map{"initial_publication_complete": true}
	result := value.Map{"report": value.Map{"initial_publication": initial}}
	path := filepath.Join(m.root, j.r.ID, "run.json")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.retainInitialAssociation(j, linked, result); err == nil {
		t.Fatal("save unexpectedly succeeded")
	}
	if j.r.DevelopmentPR != nil || j.r.Result["prior"] != true || !j.r.Updated.IsZero() {
		t.Fatal("in-memory association exposed before durable save", j.r)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := m.retainInitialAssociation(j, linked, result); err != nil {
		t.Fatal(err)
	}
	snapshot := m.public(context.Background(), j.r, true)
	initial["initial_publication_complete"] = false
	stored := value.Obj(value.Obj(value.Obj(snapshot["result"])["report"])["initial_publication"])
	if stored["initial_publication_complete"] != true || j.r.DevelopmentPR != linked {
		t.Fatal("retained result aliases the mutable handoff", snapshot)
	}
}

func TestNaturalConfigurationAdmission(t *testing.T) {
	t.Parallel()
	for _, skill := range []string{"dk-workflows-go:dk-config", "dk-workflows:dk-preferences"} {
		in := inputFixture(t)
		in.Skill = skill
		in.Inputs = nil
		got, err := normalize(in)
		if err != nil || got.Inputs["action"] != "request" || got.Request != in.Request {
			t.Fatal(got, err)
		}
		in.Inputs = value.Map{"admission": value.Map{"id": "untrusted"}}
		if _, err = normalize(in); err == nil {
			t.Fatal("implicit admission accepted")
		}
		in.Inputs = value.Map{"action": "inspect"}
		got, err = normalize(in)
		if err != nil || got.Inputs["action"] != "inspect" {
			t.Fatal(got, err)
		}
	}
}

func TestTerminalSaveSerializesOwnerRetirement(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	finish := make(chan struct{})
	m := testManager(t, func(ctx context.Context, _ string, _ Input) (value.Map, error) {
		close(started)
		select {
		case <-finish:
			return nil, errors.New("publication uncertain")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	row, err := m.Start(t.Context(), inputFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("owner did not start")
	}
	id := value.String(row["id"])
	observed := make(chan bool, 1)
	m.mu.Lock()
	j := m.active[id]
	cancel := j.cancel
	// Probe the exact interval after run.json is saved and before the
	// worker releases ownership, without racing a timer against the writer.
	j.cancel = func() {
		cancel()
		acquired := m.mu.TryLock()
		if acquired {
			m.mu.Unlock()
		}
		observed <- acquired
	}
	m.mu.Unlock()
	close(finish)
	select {
	case acquired := <-observed:
		if acquired {
			t.Fatal("Resume could return the stale active failure")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("owner did not retire")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active[id] != nil {
		t.Fatal("terminal owner still active")
	}
}
