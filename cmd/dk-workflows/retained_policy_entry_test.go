package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func awaitPolicyOwnerRelease(t *testing.T, parent context.Context, loc storage.Locations, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	root, err := loc.Path("tasks")
	if err != nil {
		t.Fatal(err)
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		if err = ctx.Err(); err != nil {
			t.Fatal("workflow owner did not release after terminal observation", err)
		}
		unlock, lockErr := storage.TryLockExisting(filepath.Join(root, "plugin-runs", id, ".lock"))
		if lockErr == nil {
			unlock()
			return
		}
		if !storage.LockHeld(lockErr) {
			t.Fatal(lockErr)
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

func waitPolicyTerminal(t *testing.T, ctx context.Context, m *plugin.Manager, id string) value.Map {
	t.Helper()
	out, err := awaitPolicyTerminal(ctx, m, id)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func awaitPolicyTerminal(ctx context.Context, m *plugin.Manager, id string) (value.Map, error) {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// The fixture's existing total deadline also bounds evidence reads.
		// Short polling must not manufacture a shorter authority-read deadline.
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

func TestRetainedCLIContinuationSelectsOriginalsAfterRouting(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"missing", "corrupt"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			t.Cleanup(cancel)
			loc := storage.Locations{Home: t.TempDir()}
			directory, runtime := t.TempDir(), filepath.Join(t.TempDir(), "not-installed")
			for _, path := range []string{"a.go", "b.go"} {
				if err := os.WriteFile(filepath.Join(directory, path), []byte("original source\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			m, err := plugin.New(ctx, loc, workflowRunner(loc, runtime, "codex", "", 2))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer closeCancel()
				if err := m.Close(closeCtx); err != nil {
					t.Error(err)
				}
			})
			var rules []policies.Policy
			for _, path := range []string{"a.go", "b.go"} {
				p := cliPolicy()
				p.ID, p.Scope.Semantic = path, ""
				p.Scope.Paths = []decisions.Selector{{Kind: "file", Path: path}}
				rules = append(rules, p)
			}
			in := plugin.Input{Skill: "dk-workflows:dk-pr-fix", Directory: directory, Request: rules[0].Source.Quote, DecisionPolicies: &policies.Admission{Policies: rules}, Options: value.Map{"tasks": []any{value.Map{"skill": "dk-workflows:dk-config"}, value.Map{"skill": "dk-workflows:dk-config"}, value.Map{"skill": "dk-workflows:dk-config"}}, "finalizers": []any{}, "alternatives": value.Map{"enabled": false}, "simplification": value.Map{"enabled": false}}, Inputs: value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci", "task_dependencies": value.Map{"0": []any{}, "1": []any{"0"}, "2": []any{}}, "task_bindings": value.Map{"0": value.Map{"paths": []any{"a.go"}}, "1": value.Map{"paths": []any{"a.go"}}, "2": value.Map{"paths": []any{"b.go"}}}}}
			accepted, err := m.Start(ctx, in)
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(accepted["id"])
			first := waitPolicyTerminal(t, ctx, m, id)
			awaitPolicyOwnerRelease(t, ctx, loc, id)
			control, err := tasks.OpenWorkflow(loc, id, directory)
			if err != nil {
				t.Fatal(err)
			}
			state, err := policies.Read(ctx, control)
			if err != nil || len(state.Questions) != 2 || first["state"] != "blocked" {
				t.Fatal("real retained CLI did not ask two scoped questions", state, first, err)
			}
			var a policies.Question
			for _, q := range state.Questions {
				if q.Policy == "a.go" {
					a = q
				}
				if _, err = m.Answer(ctx, id, policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Yes, includes this task", Interpretation: "includes this task"}); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(control.Root, "decision-answers", a.ID+".json")
			if damage == "missing" {
				err = os.Remove(path)
			} else {
				err = os.WriteFile(path, []byte("damaged original"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := storage.Read(filepath.Join(control.Root, "control.json"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = m.Resume(ctx, id, tasks.Continuation{}); err != nil {
				t.Fatal("known disjoint original loss blocked continuation admission", err)
			}
			second := waitPolicyTerminal(t, ctx, m, id)
			awaitPolicyOwnerRelease(t, ctx, loc, id)
			after, err := storage.Read(filepath.Join(control.Root, "control.json"))
			b := value.Obj(value.Obj(after["tasks"])[id+"/2"])
			if err != nil || second["state"] != "blocked" || b["state"] != "succeeded" || value.Obj(after["tasks"])[id+"/0"] != nil || value.Obj(after["tasks"])[id+"/1"] != nil {
				t.Fatal("retained CLI failed scoped dispatch or released affected/dependent work", second, after, err)
			}
			if !value.Equal(before["go_decision_policies"], after["go_decision_policies"]) || before["identity"] != after["identity"] {
				t.Fatal("continuation changed accepted questions, answers or task identity")
			}
			reports := value.List(second["decision_reports"])
			if len(reports) != 2 {
				t.Fatal("continuation duplicated reports", reports)
			}
			for _, raw := range reports {
				report := value.Obj(raw)
				if report["question"] == a.ID && report["state"] != "evidence-unavailable" {
					t.Fatal("private report hid unavailable original", report)
				}
			}
			if _, err = policies.Read(ctx, control); err == nil {
				t.Fatal("full original audit accepted unavailable affected evidence")
			}
			if _, err = os.Stat(runtime); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("deterministic continuation created native identities or consumed native allowance", err)
			}
			// A second real continuation reuses B's exact completed checkpoint;
			// A and its dependent remain denied without budgets/history reset.
			if _, err = m.Resume(ctx, id, tasks.Continuation{}); err != nil {
				t.Fatal(err)
			}
			_ = waitPolicyTerminal(t, ctx, m, id)
			awaitPolicyOwnerRelease(t, ctx, loc, id)
			repeated, _ := storage.Read(filepath.Join(control.Root, "control.json"))
			if !value.Equal(after["tasks"], repeated["tasks"]) || !value.Equal(after["go_decision_policies"], repeated["go_decision_policies"]) {
				t.Fatal("repeated continuation changed task receipt, attempts or question history")
			}
			// Ambiguous routing is globally restrictive, even for B. The failed
			// read must preserve the damaged bytes rather than repair/recreate.
			delete(value.Obj(value.Obj(repeated["go_decision_policies"])["question_authority"]), a.ID)
			delete(value.Obj(value.Obj(repeated["go_decision_policies"])["questions"]), a.ID)
			if err = storage.Write(filepath.Join(control.Root, "control.json"), repeated); err != nil {
				t.Fatal(err)
			}
			corrupt, _ := os.ReadFile(filepath.Join(control.Root, "control.json"))
			if _, err = m.Resume(ctx, id, tasks.Continuation{}); err == nil {
				t.Fatal("damaged routing reached retained dispatch")
			}
			// The retained CLI independently rejects the same routing damage,
			// even when entered directly with its last real runner request.
			var output, diagnostics bytes.Buffer
			if err = command(ctx, []string{"run", "--input", filepath.Join(control.Root, "request.json"), "--runtime", runtime, "--directory", directory, "--run", id, "--cycle", id, "--concurrency", "2"}, &output, &diagnostics, loc); err == nil || output.Len() != 0 {
				t.Fatal("retained CLI globally accepted ambiguous routing", err, output.String(), diagnostics.String())
			}
			preserved, _ := os.ReadFile(filepath.Join(control.Root, "control.json"))
			if string(corrupt) != string(preserved) {
				t.Fatal("global routing denial rewrote history")
			}
		})
	}
}

func TestRetainedCLIQuestionHistorySealAndLegacyEnvelope(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unanswered-paired-all", "answered-paired-all", "missing-seal", "downgraded-v1", "legacy-v0"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			t.Cleanup(cancel)
			loc := storage.Locations{Home: t.TempDir()}
			directory, runtime := t.TempDir(), filepath.Join(t.TempDir(), "not-installed")
			m, err := plugin.New(ctx, loc, workflowRunner(loc, runtime, "codex", "", 1))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := m.Close(ctx); err != nil {
					t.Error(err)
				}
			})
			policy := cliPolicy()
			accepted, err := m.Start(ctx, plugin.Input{Skill: "dk-workflows:dk-config", Directory: directory, Request: policy.Source.Quote, DecisionPolicies: &policies.Admission{Policies: []policies.Policy{policy}}, Inputs: value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"}})
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(accepted["id"])
			_ = waitPolicyTerminal(t, ctx, m, id)
			awaitPolicyOwnerRelease(t, ctx, loc, id)
			control, _ := tasks.OpenWorkflow(loc, id, directory)
			state, err := policies.Read(ctx, control)
			if err != nil || len(state.Questions) != 1 {
				t.Fatal(state, err)
			}
			var q policies.Question
			for _, q = range state.Questions {
			}
			answer := policies.Answer{Question: q.ID, Governing: q.Governing, Statement: "Yes, includes this task", Interpretation: "includes this task"}
			if mode != "unanswered-paired-all" {
				if _, err = m.Answer(ctx, id, answer); err != nil {
					t.Fatal(err)
				}
			}
			path, runPath := filepath.Join(control.Root, "control.json"), filepath.Join(control.Root, "run.json")
			record, _ := storage.Read(path)
			s := value.Obj(record["go_decision_policies"])
			switch mode {
			case "unanswered-paired-all", "answered-paired-all":
				s["questions"], s["question_authority"] = value.Map{}, value.Map{}
			case "missing-seal":
				delete(s, "question_history")
			case "downgraded-v1", "legacy-v0":
				delete(s, "version")
				delete(s, "question_authority")
				delete(s, "question_history")
				delete(value.Obj(value.Obj(s["questions"])[q.ID]), "answer_original")
				if mode == "legacy-v0" {
					envelope, _ := storage.Read(runPath)
					delete(envelope, "policy_decision_version")
					if err = storage.Write(runPath, envelope); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err = storage.Write(path, record); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			beforeRun, _ := os.ReadFile(runPath)
			originalPath := filepath.Join(control.Root, "decision-answers", q.ID+".json")
			original, _ := os.ReadFile(originalPath)
			if mode == "legacy-v0" {
				if status, err := m.StatusContext(ctx, id); err != nil || value.Obj(value.List(status["decision_reports"])[0])["state"] != "answered" {
					t.Fatal("genuine legacy envelope lost original report", status, err)
				}
				if _, err = m.Resume(ctx, id, tasks.Continuation{}); err != nil {
					t.Fatal("legacy continuation compatibility lost", err)
				}
				if out := waitPolicyTerminal(t, ctx, m, id); out["state"] != "succeeded" {
					t.Fatal("legacy inline clarification failed actual retained CLI consumption", out)
				}
				awaitPolicyOwnerRelease(t, ctx, loc, id)
				current, err := policies.Read(ctx, control)
				if err != nil || current.Version != 0 || current.QuestionHistory != nil || current.Questions[q.ID].Answer.Source != value.Hash([]byte(answer.Statement)) {
					t.Fatal("legacy evidence migrated or original changed", current, err)
				}
			} else {
				if _, err = m.StatusContext(ctx, id); err == nil {
					t.Fatal("history loss disappeared from status")
				}
				if _, err = m.Resume(ctx, id, tasks.Continuation{}); err == nil {
					t.Fatal("history loss reached continuation")
				}
				if _, err = m.Answer(ctx, id, answer); err == nil {
					t.Fatal("answer rebuilt lost history")
				}
				var out, diagnostics bytes.Buffer
				if err = command(ctx, []string{"run", "--input", filepath.Join(control.Root, "request.json"), "--runtime", runtime, "--directory", directory, "--run", id, "--cycle", id, "--concurrency", "1"}, &out, &diagnostics, loc); err == nil || out.Len() != 0 {
					t.Fatal("retained CLI admitted history loss/downgrade", err, out.String(), diagnostics.String())
				}
				after, _ := os.ReadFile(path)
				afterRun, _ := os.ReadFile(runPath)
				if string(before) != string(after) || string(beforeRun) != string(afterRun) {
					t.Fatal("failed history admission rewrote control, identity or allowances")
				}
			}
			afterOriginal, _ := os.ReadFile(originalPath)
			if string(original) != string(afterOriginal) {
				t.Fatal("history admission replaced immutable original")
			}
			if _, err = os.Stat(runtime); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("history admission created native work", err)
			}
		})
	}
}

func TestRetainedCLITerminalPollingKeepsParentEvidenceBound(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	loc := storage.Locations{Home: t.TempDir()}
	directory := t.TempDir()
	m, err := plugin.New(ctx, loc, workflowRunner(loc, filepath.Join(t.TempDir(), "not-installed"), "codex", "", 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		if err := m.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	policy := cliPolicy()
	accepted, err := m.Start(ctx, plugin.Input{Skill: "dk-workflows:dk-config", Directory: directory, Request: policy.Source.Quote, DecisionPolicies: &policies.Admission{Policies: []policies.Policy{policy}}, Inputs: value.Map{"action": "inspect", "skill": "dk-workflows:dk-ci"}})
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(accepted["id"])
	_ = waitPolicyTerminal(t, ctx, m, id)
	awaitPolicyOwnerRelease(t, ctx, loc, id)
	w, err := tasks.OpenWorkflow(loc, id, directory)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := storage.TryLock(filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { unlock() }()
	type result struct {
		out value.Map
		err error
	}
	done := make(chan result, 1)
	finished := make(chan struct{})
	go func() { defer close(finished); out, e := awaitPolicyTerminal(ctx, m, id); done <- result{out, e} }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Error("terminal fixture reader did not join")
		}
	})
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	select {
	case early := <-done:
		t.Fatal("evidence read inherited a short polling deadline", early.err)
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	unlock()
	unlock = func() {}
	select {
	case got := <-done:
		if got.err != nil || got.out["state"] != "blocked" {
			t.Fatal("released real evidence lock was not read", got)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Genuine caller expiry remains fatal; no unavailable-evidence retry is
	// hidden inside the polling helper.
	unlock, err = storage.TryLock(filepath.Join(w.Root, ".control.lock"))
	if err != nil {
		t.Fatal(err)
	}
	short, shortCancel := context.WithTimeout(ctx, 40*time.Millisecond)
	out, err := awaitPolicyTerminal(short, m, id)
	shortCancel()
	if out != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("caller expiry became terminal success", out, err)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	out, err = awaitPolicyTerminal(cancelled, m, id)
	if out != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation became terminal success", out, err)
	}
	unlock()
	unlock = func() {}
	path := filepath.Join(w.Root, "control.json")
	record, err := storage.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	delete(value.Obj(record["go_decision_policies"]), "question_history")
	if err = storage.Write(path, record); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if out, err = awaitPolicyTerminal(ctx, m, id); err == nil || out != nil {
		t.Fatal("damaged evidence was suppressed", out, err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("failed observation repaired history")
	}
}
