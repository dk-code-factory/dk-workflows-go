package workflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func refreshEffect(before string, mode uint32, after string) fileEffect {
	return fileEffect{Kind: "modify", Path: "modify.go", Expected: value.Hash([]byte(before)), ExpectedMode: mode, Content: after, Mode: mode}
}
func refreshKey(f *implementationFixture, r Request) string {
	return tasks.Key(f.store.Subject, r.ID, "dk-workflows-go:leaf", nil)
}

func TestManagedImplementationAppliedInputsExplicitReassessment(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"source", "mode", "decision", "knowledge"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			run := productionSiblingRunner(t, f)
			a := siblingRequest(f, "implementation-refresh-A", "modify.go")
			first, err := run(a, []fileEffect{allImplementationEffects()[1]})
			if err != nil || !first.Complete {
				t.Fatal(first, err)
			}
			original, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			key := refreshKey(f, a)
			old := value.Obj(value.Obj(original["entries"])[key])
			oldRef := value.Clone(old["result"])
			oldSaved, err := f.store.Saved(old)
			if err != nil {
				t.Fatal(err)
			}
			oldEffects := value.Clone(old["go_source_edits"])
			before, mode := "after\n", uint32(0644)
			switch change {
			case "source", "mode":
				e := refreshEffect(before, mode, "sibling\n")
				if change == "mode" {
					e.Kind = "mode"
					e.Content = ""
					e.Mode = 0600
					mode = 0600
				} else {
					before = "sibling\n"
				}
				if out, err := run(siblingRequest(f, "implementation-refresh-B", "modify.go"), []fileEffect{e}); err != nil || !out.Complete {
					t.Fatal(out, err)
				}
			case "decision":
				addCapacityDecision(t, f.runtime, "selected-refresh")
			case "knowledge":
				s, err := f.runtime.decisionStore()
				if err != nil {
					t.Fatal(err)
				}
				saveWorkflowKnowledge(t, s, workflowKnowledge(t, s, "selected-refresh", "modify.go"))
			}
			paid := f.calls
			if out, err := run(a, nil); err == nil || out.Complete || f.calls != paid {
				t.Fatal("ordinary reuse reassessed changed inputs", out, err, f.calls)
			}
			f.managed.Start.Retry = true
			out, err := run(a, []fileEffect{refreshEffect(before, mode, "refreshed\n")})
			if err != nil || !out.Complete || out.Reused || f.calls != paid+1 {
				t.Fatal("explicit applied refresh failed", change, out, err, f.calls)
			}
			manifest, err := f.store.Read()
			if err != nil {
				t.Fatal(err)
			}
			entry := value.Obj(value.Obj(manifest["entries"])[key])
			attempts := value.List(entry["attempts"])
			if len(attempts) != 2 || value.Obj(attempts[0])["id"] != value.Obj(value.List(old["attempts"])[0])["id"] {
				t.Fatal("original attempt replaced", entry)
			}
			if !value.Equal(value.List(entry["go_source_edits"])[0], value.List(oldEffects)[0]) {
				t.Fatal("original effect artifacts changed")
			}
			saved, err := f.store.Saved(value.Merge(old, value.Map{"result": oldRef}))
			if err != nil || !value.Equal(saved, oldSaved) {
				t.Fatal("original report/receipt erased", err)
			}
			if err = f.sdk.validateEvidence(context.Background(), a.ID, first.NativeEvidence); err != nil {
				t.Fatal("original native refs invalidated", err)
			}
			if len(value.List(value.Obj(value.Obj(manifest["runs"])[f.managed.Start.Run])["cycles"])) != 2 {
				t.Fatal("refresh did not spend original retained cycles")
			}
			f.managed.Start.Retry = false
			native := f.nativeCalls
			for i := 0; i < 2; i++ {
				reused, err := run(a, nil)
				if err != nil || !reused.Complete || !reused.Reused || f.calls != paid+1 || f.nativeCalls != native || !value.Equal(reused.NativeEvidence, out.NativeEvidence) {
					t.Fatal("new generation trapped/replayed", reused, err, f.calls)
				}
				current, err := f.store.Read()
				if err != nil || !value.Equal(current, manifest) {
					t.Fatal("restart changed history", err)
				}
			}
		})
	}
}

func TestManagedImplementationRefreshedGenerationWithoutEffects(t *testing.T) {
	t.Parallel()
	f := newImplementationFixture(t)
	run := productionSiblingRunner(t, f)
	a := siblingRequest(f, "implementation-refresh-A", "modify.go")
	if out, err := run(a, []fileEffect{allImplementationEffects()[1]}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	if out, err := run(siblingRequest(f, "implementation-refresh-B", "modify.go"), []fileEffect{refreshEffect("after\n", 0644, "sibling\n")}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	f.managed.Start.Retry = true
	if out, err := run(a, nil); err != nil || !out.Complete {
		t.Fatal("refresh without effects", out, err)
	}
	f.managed.Start.Retry = false
	if out, err := run(a, nil); err != nil || !out.Complete || !out.Reused || f.calls != 3 {
		t.Fatal(out, err, f.calls)
	}
	if out, err := run(siblingRequest(f, "implementation-refresh-C", "modify.go"), []fileEffect{refreshEffect("sibling\n", 0644, "sibling-again\n")}); err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	f.managed.Start.Retry = true
	if out, err := run(a, []fileEffect{refreshEffect("sibling-again\n", 0644, "new-generation\n")}); err != nil || !out.Complete {
		t.Fatal("next generation baseline", out, err)
	}
	f.managed.Start.Retry = false
	if out, err := run(a, nil); err != nil || !out.Complete || !out.Reused || f.calls != 5 {
		t.Fatal(out, err, f.calls)
	}
}

func TestManagedImplementationAppliedReassessmentPreservesDenials(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"no-retry", "exhausted", "claim", "foreign", "missing-proof", "assignment", "runtime", "options", "permissions", "behavior", "binding"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			if damage == "exhausted" {
				f.managed.Start.Limits = value.Map{"review_cycles": 1}
			}
			run := productionSiblingRunner(t, f)
			a, b := siblingRequest(f, "implementation-refresh-A", "modify.go"), siblingRequest(f, "implementation-refresh-B", "modify.go")
			if out, err := run(a, []fileEffect{allImplementationEffects()[1]}); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			out, err := run(b, []fileEffect{refreshEffect("after\n", 0644, "sibling\n")})
			if err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			if damage == "claim" {
				f.managed.Start.Retry = true
				f.fault = func(point string) error {
					if point == "after-intent" {
						return context.Canceled
					}
					return nil
				}
				out, err = run(a, []fileEffect{refreshEffect("sibling\n", 0644, "proposed\n")})
				if err == nil || out.Complete {
					t.Fatal("refresh did not retain unfinished original claim", out, err)
				}
			}
			f.fault = nil
			f.managed.Start.Retry = damage != "no-retry"
			switch damage {
			case "foreign":
				if err = os.WriteFile(filepath.Join(f.directory, "foreign.go"), []byte("preserve"), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing-proof":
				m, err := f.store.Read()
				if err != nil {
					t.Fatal(err)
				}
				delete(value.Obj(m["entries"]), refreshKey(f, b))
				if err = storage.Write(f.store.Manifest(), m); err != nil {
					t.Fatal(err)
				}
			case "assignment":
				a.Invocation.Instructions += " Changed governing instructions."
			case "runtime":
				f.sdk.Model = "gpt-different-runtime"
			case "options":
				a.Invocation.Options = value.Map{"different": true}
			case "permissions":
				a.Invocation.Options = value.Map{"permissions": value.Map{"push_commits": false}}
			case "behavior":
				a.Invocation.Behavior = value.Map{"implementation": value.Map{"append": "Require additional original authority."}}
			case "binding":
				paths := []string{"modify.go", "mode.go"}
				a.Binding = &StageBinding{Paths: &paths}
			}
			paid := f.calls
			out, err = run(a, nil)
			if err == nil || out.Complete || f.calls != paid {
				t.Fatal("unsafe reassessment admitted", damage, out, err, f.calls, paid)
			}
			if damage == "foreign" {
				raw, err := os.ReadFile(filepath.Join(f.directory, "foreign.go"))
				if err != nil || string(raw) != "preserve" {
					t.Fatal("foreign bytes removed", err)
				}
			}
		})
	}
}
