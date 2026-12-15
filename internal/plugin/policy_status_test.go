package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func policyStatusFixture(t *testing.T) (*Manager, string, *tasks.Workflow) {
	t.Helper()
	var m *Manager
	m = testManager(t, func(ctx context.Context, id string, in Input) (value.Map, error) {
		w, err := tasks.OpenWorkflow(m.locations, id, in.Directory)
		if err != nil {
			return nil, err
		}
		if err = w.Admit(ctx, "same-original-authority"); err != nil {
			return nil, err
		}
		_, gate := policies.Evaluate(ctx, w, in.SelectedPolicies, policies.Resolver{Locations: m.locations, Repository: in.SelectedPolicies.Repository}, policies.Context{Task: id, Evidence: value.Hash([]byte("same-selection"))})
		state := "succeeded"
		if gate != nil {
			state = "blocked"
		}
		out := value.Map{"complete": gate == nil, "report": value.Map{"workflow_state": state}}
		raw, _ := json.Marshal(out)
		return out, w.FinishRun(ctx, state, raw)
	})
	in := policyInput(t)
	accepted, err := m.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	if result := waitTerminal(t, m, id); result["state"] != "blocked" {
		t.Fatal(result)
	}
	awaitWorkflowOwnerRelease(t, m, id)
	w, err := tasks.OpenWorkflow(m.locations, id, in.Directory)
	if err != nil {
		t.Fatal(err)
	}
	state, err := policies.Read(context.Background(), w)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range state.Questions {
		if err = policies.AnswerQuestion(context.Background(), w, policies.Resolver{Locations: m.locations, Repository: state.Profile.Repository}, policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Yes, includes this source", Interpretation: "includes this source"}); err != nil {
			t.Fatal(err)
		}
	}
	return m, id, w
}

func TestDecisionPolicyStatusWaitBoundsIncludeControlLock(t *testing.T) {
	t.Parallel()
	m, id, w := policyStatusFixture(t)
	before, err := os.ReadFile(filepath.Join(w.Root, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := storage.TryLock(filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { unlock() }()
	type result struct {
		status value.Map
		err    error
	}
	for _, mode := range []string{"wait-deadline", "caller-deadline", "cancelled", "zero-wait", "legacy-status"} {
		t.Run(mode, func(t *testing.T) {
			// Keep serial: cases share the parent's held lock and its release/recovery assertions.
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			if mode == "cancelled" {
				cancel()
			}
			done := make(chan result, 1)
			go func() {
				var r value.Map
				var err error
				switch mode {
				case "zero-wait":
					r, err = m.Wait(context.Background(), id, 0)
				case "legacy-status":
					r, err = m.Status(id)
				case "wait-deadline":
					r, err = m.Wait(context.Background(), id, 40*time.Millisecond)
				default:
					r, err = m.Wait(ctx, id, 20*time.Second)
				}
				done <- result{r, err}
			}()
			select {
			case r := <-done:
				if r.status != nil || r.err == nil {
					t.Fatal("unavailable policy evidence silently omitted", r)
				}
				if (mode == "wait-deadline" || mode == "caller-deadline") && !errors.Is(r.err, context.DeadlineExceeded) || mode == "cancelled" && !errors.Is(r.err, context.Canceled) {
					t.Fatal("caller/wait bound lost", mode, r.err)
				}
			case <-time.After(time.Second):
				// Release the held lock before failing, to reap a regressed reader.
				unlock()
				unlock = func() {}
				select {
				case late := <-done:
					t.Fatal("status policy read ignored local wait/cancellation bound", mode, late.err)
				case <-time.After(time.Second):
					t.Fatal("status reader remained stalled after lock release", mode)
				}
			}
		})
	}
	// A current read may wait normally and then return the complete retained
	// profile/question/answer after the owner releases its transaction.
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	go func() { r, err := m.Wait(ctx, id, time.Second); done <- result{r, err} }()
	unlock()
	unlock = func() {}
	select {
	case r := <-done:
		if r.err != nil || r.status["state"] != "blocked" || len(value.Obj(value.Obj(r.status["decision_policies"])["questions"])) != 1 {
			t.Fatal("released lock did not restore complete policy evidence", r)
		}
	case <-ctx.Done():
		t.Fatal("released status read did not complete", ctx.Err())
	}
	if r, err := m.Wait(context.Background(), id, 0); err != nil || r["decision_policies"] == nil {
		t.Fatal("zero wait could not read available validated policy", r, err)
	}
	after, err := os.ReadFile(filepath.Join(w.Root, "control.json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("status changed original authority/questions/answers/allowances", err)
	}
}

func TestDecisionPolicyMCPStatusCancellationAndShutdownReleaseContendedReads(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"workflow_status", "wait_workflow", "list_workflows", "answer_workflow"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			m, id, w := policyStatusFixture(t)
			c := clientFixture(t, m)
			c.initialize(t)
			unlock, err := storage.TryLock(filepath.Join(w.Root, ".control.lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			args := value.Map{"id": id}
			if tool == "list_workflows" {
				args = value.Map{}
			} else if tool == "answer_workflow" {
				args = value.Map{"id": id, "question": "retained-question", "governing": "retained-governing", "statement": "explicit answer", "interpretation": "explicit answer"}
			}
			c.send(t, "blocked", "tools/call", toolParams(tool, args))
			c.send(t, "", "notifications/cancelled", value.Map{"requestId": "blocked"})
			select {
			case reply := <-c.replies:
				result := value.Obj(reply["result"])
				if reply["id"] != "blocked" || result["isError"] != true || result["structuredContent"] != nil || !strings.Contains(value.String(value.Obj(value.List(result["content"])[0])["text"]), "context canceled") {
					t.Fatal("MCP policy read ignored cancellation or hid evidence loss", reply)
				}
			case <-time.After(time.Second):
				t.Fatal("actual MCP dispatch discarded status-read cancellation")
			}
		})
	}
	t.Run("parent-shutdown", func(t *testing.T) {
		t.Parallel()
		m, id, w := policyStatusFixture(t)
		unlock, err := storage.TryLock(filepath.Join(w.Root, ".control.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		input, writer := io.Pipe()
		defer writer.Close()
		stopInput := context.AfterFunc(ctx, func() { _ = input.Close() })
		defer stopInput()
		var output bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- Serve(ctx, input, &output, m) }()
		encoder := json.NewEncoder(writer)
		for _, message := range []value.Map{
			{"jsonrpc": "2.0", "id": "init", "method": "initialize", "params": value.Map{"protocolVersion": "2025-06-18"}},
			{"jsonrpc": "2.0", "method": "notifications/initialized"},
			{"jsonrpc": "2.0", "id": "blocked", "method": "tools/call", "params": toolParams("workflow_status", value.Map{"id": id})},
		} {
			if err := encoder.Encode(message); err != nil {
				t.Fatal(err)
			}
		}
		// Successful frame delivery proves Serve installed its normal scanner
		// shutdown path; the early-startup fixture unblocker is no longer needed.
		stopInput()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("server workers.Wait outlived parent cancellation under policy lock")
		}
	})
}

type policyDeadlineContext struct{ context.Context }

func (c policyDeadlineContext) Err() error {
	if context.Cause(c.Context) == context.DeadlineExceeded {
		return context.DeadlineExceeded
	}
	return c.Context.Err()
}

// Force child contexts to observe this controlled Err rather than the wrapped
// cancellation node. The fixture carries no request values or capabilities.
func (c policyDeadlineContext) Value(any) any { return nil }

func TestDecisionPolicyWaitExpiryPreservesOnlyValidatedObservations(t *testing.T) {
	t.Parallel()
	m := testManager(t, func(ctx context.Context, _ string, _ Input) (value.Map, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	in := policyInput(t)
	in.DecisionPolicies.Policies[0].Ambiguity = ""
	accepted, err := m.Start(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	w, err := tasks.OpenWorkflow(m.locations, id, in.Directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, boundary := range []string{"entry-after-expiry", "unavailable-evidence", "caller-cancelled", "no-valid-observation"} {
		t.Run(boundary, func(t *testing.T) {
			// Keep serial: cases share a workflow and one case holds its control lock while other cases need readable evidence.
			parent, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			deadline, expire := context.WithCancelCause(parent)
			defer expire(context.Canceled)
			waiting := policyDeadlineContext{deadline}
			polls := make(chan time.Time, 1)
			calls := 0
			var original value.Map
			result, err := waitWorkflowPoll(parent, waiting, polls, func(ctx context.Context) (value.Map, error) {
				calls++
				if calls == 1 && boundary != "no-valid-observation" {
					r, err := m.StatusContext(ctx, id)
					original = r
					polls <- time.Now()
					return r, err
				}
				// Force the race after the wait loop's pre-poll check, through the
				// actual status entry/lock read, without relying on timer scheduling.
				switch boundary {
				case "entry-after-expiry", "no-valid-observation":
					expire(context.DeadlineExceeded)
				case "unavailable-evidence":
					// Admission can return before the background worker finishes its
					// short control update. Acquire our deliberate contention fixture
					// with a deadline rather than assuming that update has finished.
					unlock, err := storage.Lock(parent, filepath.Join(w.Root, ".control.lock"))
					if err != nil {
						t.Fatal(err)
					}
					defer unlock()
					reading, stop := context.WithTimeout(parent, 40*time.Millisecond)
					defer stop()
					r, err := m.StatusContext(reading, id)
					expire(context.DeadlineExceeded)
					return r, err
				case "caller-cancelled":
					cancel()
				}
				return m.StatusContext(ctx, id)
			})
			if boundary == "entry-after-expiry" {
				if err != nil || result == nil || !value.Equal(result, original) || result["decision_policies"] == nil || terminal(value.String(result["state"])) || calls != 2 {
					t.Fatal("internal poll expiry discarded a validated nonterminal observation", result, err, calls)
				}
			} else {
				if result != nil || err == nil {
					t.Fatal("unavailable/unobserved/cancelled evidence became success", boundary, result, err)
				}
				if boundary == "caller-cancelled" && !errors.Is(err, context.Canceled) || boundary != "caller-cancelled" && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("wrong wait disposition", boundary, err)
				}
			}
		})
	}
}

func TestDecisionPolicyMCPNormalWaitExpirationReturnsCurrentRunSnapshot(t *testing.T) {
	t.Parallel()
	for _, policy := range []bool{false, true} {
		t.Run(map[bool]string{false: "policy-free", true: "policy-profile"}[policy], func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{})
			m := testManager(t, func(ctx context.Context, _ string, _ Input) (value.Map, error) {
				close(started)
				<-ctx.Done()
				return nil, ctx.Err()
			})
			in := policyInput(t)
			if policy {
				in.DecisionPolicies.Policies[0].Ambiguity = ""
			} else {
				in.DecisionPolicies = nil
			}
			accepted, err := m.Start(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(accepted["id"])
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("accepted run did not start")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if r, err := m.Wait(ctx, id, 210*time.Millisecond); err != nil || r["state"] != "running" || (r["decision_policies"] != nil) != policy {
				t.Fatal("normal Manager.Wait expiry became an error", r, err)
			}
			c := clientFixture(t, m)
			c.initialize(t)
			c.send(t, "poll", "tools/call", toolParams("wait_workflow", value.Map{"id": id, "wait_seconds": 1}))
			r := structured(t, c.reply(t))
			if r["id"] != id || r["state"] != "running" || (r["decision_policies"] != nil) != policy {
				t.Fatal("normal MCP wait expiration lost validated state", r)
			}
			if current, err := m.StatusContext(ctx, id); err != nil || current["state"] != "running" {
				t.Fatal("waiting expired or canceled accepted work", current, err)
			}
		})
	}
}
