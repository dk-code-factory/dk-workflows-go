package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func waitReleasedOwner(ctx context.Context, path string) error {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		unlock, err := storage.TryLockExisting(path)
		if err == nil {
			unlock()
			return nil
		}
		if !storage.LockHeld(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func awaitWorkflowOwnerRelease(t *testing.T, m *Manager, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := waitReleasedOwner(ctx, filepath.Join(m.root, id, ".lock")); err != nil {
		t.Fatal("workflow owner did not release after terminal status", err)
	}
}

func TestDecisionAnswerOwnerLockAndUnavailableOriginalReport(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, id, control := policyStatusFixture(t)
	state, err := policies.Read(ctx, control)
	if err != nil {
		t.Fatal(err)
	}
	var q policies.Question
	for _, q = range state.Questions {
	}
	before, _ := os.ReadFile(filepath.Join(control.Root, "control.json"))
	unlock, err := storage.TryLockExisting(filepath.Join(control.Root, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Answer(ctx, id, *q.Answer); err == nil {
		unlock()
		t.Fatal("concurrent workflow ownership accepted answer")
	}
	unlock()
	after, _ := os.ReadFile(filepath.Join(control.Root, "control.json"))
	if string(before) != string(after) {
		t.Fatal("rejected concurrent answer rewrote original history")
	}
	if err = os.Remove(filepath.Join(control.Root, "decision-answers", q.ID+".json")); err != nil {
		t.Fatal(err)
	}
	status, err := m.StatusContext(ctx, id)
	if err != nil || len(value.List(status["decision_reports"])) != 1 {
		t.Fatal("known scope/original loss hid report", status, err)
	}
	report := value.Obj(value.List(status["decision_reports"])[0])
	if report["state"] != "evidence-unavailable" || report["evidence_error"] == "" || report["question"] != q.ID || report["answer_original"] != q.AnswerOriginal {
		t.Fatal("missing original was presented as actionable answer", report)
	}
	if _, err = m.Answer(ctx, id, *q.Answer); err == nil {
		t.Fatal("same answer silently recreated a lost original")
	}
	resumed, err := m.Resume(ctx, id, tasks.Continuation{})
	if err != nil || len(value.List(resumed["decision_reports"])) != 1 {
		t.Fatal("resume lost retained unavailable scope", resumed, err)
	}
	result := waitTerminal(t, m, id)
	if result["state"] != "blocked" || value.Obj(value.List(result["decision_reports"])[0])["question"] != q.ID {
		t.Fatal("missing original authorized or duplicated clarification", result)
	}
	if _, err = m.CancelContext(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Answer(ctx, id, *q.Answer); err == nil {
		t.Fatal("answer repaired original or cleared cancellation")
	}
	status, err = m.StatusContext(ctx, id)
	if err != nil || status["state"] != "canceled" {
		t.Fatal("answer cleared explicit whole-workflow stop", status, err)
	}
}

func TestDecisionAnswerWaitsForActualOwnerReleaseAfterTerminalSave(t *testing.T) {
	t.Parallel()
	started, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	var m *Manager
	m = testManager(t, func(ctx context.Context, id string, in Input) (value.Map, error) {
		control, err := tasks.OpenWorkflow(m.locations, id, in.Directory)
		if err != nil {
			return nil, err
		}
		if err = control.Admit(ctx, "same-original-owner-fixture"); err != nil {
			return nil, err
		}
		_, _ = policies.Evaluate(ctx, control, in.SelectedPolicies, policies.Resolver{Locations: m.locations, Repository: in.SelectedPolicies.Repository}, policies.Context{Task: id, Evidence: value.Hash([]byte("same-selection"))})
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		out := value.Map{"complete": false, "report": value.Map{"workflow_state": "blocked"}}
		raw, _ := json.Marshal(out)
		return out, control.FinishRun(ctx, "blocked", raw)
	})
	t.Cleanup(finish)
	accepted, err := m.Start(context.Background(), policyInput(t))
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("owner fixture did not start")
	}
	// Suspend the actual file lock release after the terminal save.
	// Status polling cannot establish that the owner has released it.
	releaseOwner := make(chan struct{})
	m.mu.Lock()
	j := m.active[id]
	original := j.unlock
	j.unlock = func() {
		<-releaseOwner
		original()
	}
	m.mu.Unlock()
	unlock := sync.OnceFunc(func() { close(releaseOwner) })
	t.Cleanup(unlock)
	finish()
	result := waitTerminal(t, m, id)
	if result["state"] != "blocked" {
		t.Fatal(result)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if err = waitReleasedOwner(ctx, filepath.Join(m.root, id, ".lock")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("terminal status was confused with released ownership", err)
	}
	var q policies.Question
	for _, raw := range value.Obj(value.Obj(result["decision_policies"])["questions"]) {
		if err = policies.Decode(raw, &q); err != nil {
			t.Fatal(err)
		}
	}
	answer := policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Yes, includes parsing", Interpretation: "includes parsing"}
	if _, err = m.Answer(context.Background(), id, answer); err == nil {
		t.Fatal("still-active owner accepted answer")
	}
	unlock()
	awaitWorkflowOwnerRelease(t, m, id)
	if _, err = m.Answer(context.Background(), id, answer); err != nil {
		t.Fatal("released owner could not accept exact answer", err)
	}
}
