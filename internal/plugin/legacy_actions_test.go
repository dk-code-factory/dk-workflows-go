package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestBaseVersion0ManagerAnswerResumeAndRetainedEntry(t *testing.T) {
	t.Parallel()
	// Bound the entire disk-backed fixture, including setup and replay under
	// parallel race instrumentation. Individual lifecycle checks remain strict.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	raw, err := os.ReadFile("../policies/testdata/base-actions-v0.json")
	if err != nil {
		t.Fatal(err)
	}
	var export struct {
		Cases map[string]struct {
			Pending  value.Map
			Context  policies.Context
			Action   policies.Action
			Question string
		} `json:"cases"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err = decoder.Decode(&export); err != nil {
		t.Fatal(err)
	}
	f := export.Cases["modify"]
	base, err := policies.Load(f.Pending)
	if err != nil {
		t.Fatal(err)
	}
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	if err = os.WriteFile(filepath.Join(directory, "protected"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Git(ctx, directory, "init"); err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Git(ctx, directory, "remote", "add", "origin", "https://github.com/owner/repo.git"); err != nil {
		t.Fatal(err)
	}
	runner := func(ctx context.Context, id string, in Input) (value.Map, error) {
		w, e := tasks.OpenWorkflow(loc, id, in.Directory)
		if e != nil {
			return nil, e
		}
		if e = w.Admit(ctx, "original-legacy-permissions"); e != nil {
			return nil, e
		}
		e = policies.CheckAction(ctx, w, in.SelectedPolicies, policies.Resolver{Locations: loc, Directory: directory, Repository: in.SelectedPolicies.Repository}, f.Context, f.Action)
		state := "succeeded"
		if e != nil {
			state = "blocked"
		}
		result := value.Map{"complete": e == nil, "report": value.Map{"workflow_state": state}}
		b, _ := json.Marshal(result)
		return result, w.FinishRun(ctx, state, b)
	}
	m, err := New(ctx, loc, runner)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		shutdown, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if e := m.Close(shutdown); e != nil {
			t.Error(e)
		}
	}()
	policy := base.Profile.Bindings[0].Policy
	accepted, err := m.Start(ctx, Input{Skill: "dk-workflows:dk-config", Directory: directory, Request: policy.Source.Quote, DecisionPolicies: &policies.Admission{Policies: []policies.Policy{policy}}, Inputs: value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"}})
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	if out, err := baseManagerTerminal(ctx, m, id); err != nil || out["state"] != "blocked" {
		t.Fatal(out, err)
	}
	awaitWorkflowOwnerRelease(t, m, id)
	w, err := tasks.OpenWorkflow(loc, id, directory)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.Root, "control.json")
	record, err := storage.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	current, err := policies.Load(record)
	if err != nil || !value.Equal(current.Profile, base.Profile) {
		t.Fatal("base profile differs from actual accepted immutable authority", current, err)
	}
	// Only install base-produced policy state. The manager control identity/tasks
	// and immutable accepted input/profile digest remain unchanged. The old run
	// envelope predates policy_decision_version, just as its policy state does.
	record["go_decision_policies"] = f.Pending["go_decision_policies"]
	if err = storage.Write(path, record); err != nil {
		t.Fatal(err)
	}
	runPath := filepath.Join(w.Root, "run.json")
	envelope, err := storage.Read(runPath)
	if err != nil {
		t.Fatal(err)
	}
	delete(envelope, "policy_decision_version")
	if err = storage.Write(runPath, envelope); err != nil {
		t.Fatal(err)
	}
	if _, err = RetainedDecisionPolicies(ctx, loc, id); err != nil {
		t.Fatal("actual retained entry rejected original v0 action scope", err)
	}
	q := base.Questions[f.Question]
	beforeInput := value.Clone(envelope["input"])
	beforeTasks := value.Clone(record["tasks"])
	if _, err = m.Answer(ctx, id, policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Permit", Interpretation: "Permit", Permit: true}); err != nil {
		t.Fatal("manager first answer to base question failed", err)
	}
	if _, err = m.Resume(ctx, id, tasks.Continuation{}); err != nil {
		t.Fatal(err)
	}
	if out, err := baseManagerTerminal(ctx, m, id); err != nil || out["state"] != "succeeded" {
		t.Fatal("old action permit failed real manager continuation", out, err)
	}
	awaitWorkflowOwnerRelease(t, m, id)
	s, err := RetainedDecisionPolicies(ctx, loc, id)
	if err != nil || s.Version != 0 || len(s.Questions) != 1 || s.Questions[q.ID].Scope.ObservedSources != nil || !value.Equal(q.Scope, s.Questions[q.ID].Scope) {
		t.Fatal("base identity changed through retained route", s, err)
	}
	after, _ := storage.Read(path)
	afterRun, _ := storage.Read(runPath)
	if beforeInput == nil || !value.Equal(beforeInput, afterRun["input"]) || !value.Equal(beforeTasks, after["tasks"]) || record["identity"] != after["identity"] {
		t.Fatal("answer/continuation rewrote original input, permissions or task/native budgets")
	}
}

func baseManagerTerminal(ctx context.Context, m *Manager, id string) (value.Map, error) {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		out, err := m.StatusContext(ctx, id)
		if err != nil {
			return nil, err
		}
		if out["state"] != "queued" && out["state"] != "running" {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}
