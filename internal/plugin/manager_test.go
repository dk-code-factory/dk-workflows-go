package plugin

import (
	"context"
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
	if err := storage.Write(path, r); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Resume(ctx, id, tasks.Continuation{}); err == nil {
		t.Fatal("missing checkpoints replayed")
	}
	w, _ := tasks.OpenWorkflow(m.locations, id, in.Directory)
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
