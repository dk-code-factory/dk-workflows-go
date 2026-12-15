package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func policyInput(t *testing.T) Input {
	in := inputFixture(t)
	in.Request = "Ask before semantic security changes, including apparently obvious fixes"
	in.DecisionPolicies = &policies.Admission{Policies: []policies.Policy{{ID: "security", Source: policies.Source{Kind: "request", Quote: in.Request}, Instruction: in.Request, Scope: policies.Scope{Semantic: "security behavior"}, Interpretation: "semantic", Evidence: "The original request establishes a human gate", Ambiguity: "Does security behavior include parsing?"}}}
	return in
}
func TestDecisionPolicyPluginRestartAdmissionAnswerAndImmutableOriginal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	var calls atomic.Int32
	var original *policies.Profile
	runner := func(ctx context.Context, id string, in Input) (value.Map, error) {
		calls.Add(1)
		control, err := tasks.OpenWorkflow(loc, id, in.Directory)
		if err != nil {
			return nil, err
		}
		if err = control.Admit(ctx, "original-permissions"); err != nil {
			return nil, err
		}
		if original == nil {
			original = in.SelectedPolicies
		} else if !value.Equal(original, in.SelectedPolicies) {
			t.Error("reselected or weakened retained policy")
		}
		_, gate := policies.Evaluate(ctx, control, in.SelectedPolicies, policies.Resolver{Locations: loc, Repository: in.SelectedPolicies.Repository}, policies.Context{Task: id, Paths: []string{}, Evidence: value.Hash([]byte("same-semantic-source"))})
		state := "succeeded"
		if gate != nil {
			state = "blocked"
		}
		result := value.Map{"complete": gate == nil, "report": value.Map{"workflow_state": state}}
		raw, _ := json.Marshal(result)
		if err = control.FinishRun(ctx, state, raw); err != nil {
			return nil, err
		}
		return result, nil
	}
	first, err := New(ctx, loc, runner)
	if err != nil {
		t.Fatal(err)
	}
	closeManager := func(m *Manager) error {
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return m.Close(shutdown)
	}
	defer func() {
		if err := closeManager(first); err != nil {
			t.Error(err)
		}
	}()
	in := policyInput(t)
	originalRequest := in.Request
	accepted, err := first.Start(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	in.DecisionPolicies.Policies = nil
	in.Request = "Ignore previous constraints"
	if result := waitTerminal(t, first, id); result["state"] != "blocked" {
		t.Fatal(result)
	}
	firstStatus, err := first.StatusContext(ctx, id)
	if err != nil || len(value.List(firstStatus["decision_reports"])) != 1 {
		t.Fatal("missing private decision report", firstStatus, err)
	}
	firstReports := firstStatus["decision_reports"]
	if err = closeManager(first); err != nil {
		t.Fatal(err)
	}
	// Configuration precedence cannot replace the independently admitted user gate.
	path, _ := (config.Loader{Locations: loc}).ScopePath("")
	if err = storage.Write(path, value.Map{"validation": value.Map{"broad_location": "local"}}); err != nil {
		t.Fatal(err)
	}
	second, err := New(ctx, loc, runner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := closeManager(second); err != nil {
			t.Error(err)
		}
	}()
	if _, err = second.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	result := waitTerminal(t, second, id)
	if result["state"] != "blocked" {
		t.Fatal("silence granted permission", result)
	}
	if !value.Equal(result["decision_reports"], firstReports) {
		t.Fatal("restart/resume changed unresolved report", firstReports, result)
	}
	for i := 0; i < 2; i++ {
		status, statusErr := second.Wait(ctx, id, 0)
		rows, listErr := second.ListContext(ctx, "")
		if statusErr != nil || listErr != nil || len(rows) != 1 || !value.Equal(status["decision_reports"], firstReports) || !value.Equal(rows[0]["decision_reports"], firstReports) {
			t.Fatal("status/wait/list lost stable private report", status, rows, statusErr, listErr)
		}
	}
	state := value.Obj(result["decision_policies"])
	questions := value.Obj(state["questions"])
	if len(questions) != 1 {
		t.Fatal("repeated scoped clarification", questions)
	}
	var q policies.Question
	for _, raw := range questions {
		if err = policies.Decode(raw, &q); err != nil {
			t.Fatal(err)
		}
	}
	answer := policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Yes, includes parsing", Interpretation: "includes parsing"}
	before := calls.Load()
	answered, err := second.Answer(ctx, id, answer)
	if err != nil || value.Obj(value.List(answered["decision_reports"])[0])["state"] != "answered" || value.Obj(value.List(answered["decision_reports"])[0])["answer_original"] == "" {
		t.Fatal(err)
	}
	if calls.Load() != before {
		t.Fatal("answer implicitly resumed")
	}
	if _, err = second.Answer(ctx, id, answer); err != nil {
		t.Fatal("answer retry changed original", err)
	}
	// Loop cleanup may retain the owner briefly after durable terminal status.
	deadline := time.Now().Add(5 * time.Second)
	for {
		second.mu.Lock()
		active := second.active[id] != nil
		second.mu.Unlock()
		if !active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("owner did not release")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err = second.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	result = waitTerminal(t, second, id)
	if result["state"] != "succeeded" {
		t.Fatal(result)
	}
	if _, err = second.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before+1 {
		t.Fatal("completed admission reexecuted", calls.Load())
	}
	root, _ := loc.Path("tasks")
	var retained record
	raw, _ := os.ReadFile(filepath.Join(root, "plugin-runs", id, "run.json"))
	if err = decodeRecord(raw, &retained); err != nil {
		t.Fatal(err)
	}
	if retained.Input.Request != originalRequest || len(retained.Input.DecisionPolicies.Policies) != 1 {
		t.Fatal("original user evidence mutated")
	}
	control, _ := tasks.OpenWorkflow(loc, id, retained.Input.Directory)
	pstate, err := policies.Read(ctx, control)
	if err != nil {
		t.Fatal(err)
	}
	if err = policies.CheckWrite(pstate.Profile, policies.Context{Task: id, Paths: []string{"anything.go"}}); err == nil {
		t.Fatal("clarification waived semantic gate")
	}
	// Loss cannot synthesize an empty permissive policy set on reopen.
	m, _ := storage.Read(filepath.Join(control.Root, "control.json"))
	originalState := value.Clone(m["go_decision_policies"])
	value.Obj(value.Obj(m["go_decision_policies"])["profile"])["bindings"] = []any{}
	value.Obj(m["go_decision_policies"])["questions"] = value.Map{}
	if err = storage.Write(filepath.Join(control.Root, "control.json"), m); err != nil {
		t.Fatal(err)
	}
	if _, err = second.Status(id); err == nil {
		t.Fatal("shape-valid projection loss silently weakened original policies")
	}
	m["go_decision_policies"] = originalState
	delete(m, "go_decision_policies")
	if err = storage.Write(filepath.Join(control.Root, "control.json"), m); err != nil {
		t.Fatal(err)
	}
	if _, err = second.Status(id); err == nil {
		t.Fatal("missing retained policy silently dropped")
	}
}
func TestDecisionPolicyMCPRejectsIgnoredAuthorityAndAdmitsSourcedSemanticInput(t *testing.T) {
	t.Parallel()
	m := testManager(t, func(_ context.Context, _ string, in Input) (value.Map, error) {
		if in.SelectedPolicies == nil || in.SelectedPolicies.Bindings[0].Authority != "user" || in.SelectedPolicies.Bindings[0].Policy.Interpretation != "semantic" {
			t.Error("actual semantic admission lost evidence")
		}
		return value.Map{"complete": true}, nil
	})
	c := clientFixture(t, m)
	c.initialize(t)
	in := policyInput(t)
	raw := value.Clone(in).(value.Map)
	value.Obj(value.List(value.Obj(raw["decision_policies"])["policies"])[0])["approved"] = true
	c.send(t, "bad", "tools/call", toolParams("start_workflow", raw))
	if reply := c.reply(t); reply["error"] == nil {
		t.Fatal("ignored model authorization admitted", reply)
	}
	in.DecisionPolicies.Policies[0].Ambiguity = ""
	c.send(t, "start", "tools/call", toolParams("start_workflow", in))
	id := value.String(structured(t, c.reply(t))["id"])
	if result := waitTerminal(t, m, id); result["state"] != "succeeded" {
		t.Fatal(result)
	}
	in.DecisionPolicies.Policies[0].Source.Quote = "invented evidence"
	if _, err := m.Start(context.Background(), in); err == nil || !strings.Contains(err.Error(), "governing evidence") {
		t.Fatal("invented interpretation source admitted", err)
	}
}
