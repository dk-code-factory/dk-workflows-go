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
	for {
		if err := ctx.Err(); err != nil {
			t.Fatal(err)
		}
		out, err := m.Wait(ctx, id, 100*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		if out["state"] != "queued" && out["state"] != "running" {
			return out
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
