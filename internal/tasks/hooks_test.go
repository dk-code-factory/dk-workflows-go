package tasks

import (
	"os"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func hookCapture(t *testing.T, spec value.Map, later string) Capture {
	t.Helper()
	occurrence := value.Map{"run": "run", "cycle": "one", "phase": "before_cycle", "process": "pr-fix"}
	position := value.Merge(occurrence, value.Map{"index": 0})
	value.Obj(spec["task"])["id"] = "cycle-hook:" + value.MustDigest(position)
	spec["options"] = value.Map{"cycle_hook": position, "hook_phase": value.Map{"occurrence": occurrence, "hooks": []any{"first", later}}}
	c, err := CaptureSpec(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestHookPhaseRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, spec, _ := testStore(t)
	first := hookCapture(t, spec, "old")
	changed := hookCapture(t, spec, "new")
	if first.Fingerprint != changed.Fingerprint || first.Key != changed.Key || value.Equal(first.HookPhase, changed.HookPhase) {
		t.Fatal("list must be separate from task identity")
	}
	for _, bad := range []StartOptions{{Run: "other"}, {Run: "run", CIRepair: true}, {Run: "run", Cycle: "one"}, {Run: "run", Retry: true}, {Run: "run", CIRerun: true, Head: "head"}} {
		if _, err := s.Start(ctx, first, bad); err == nil {
			t.Fatal(bad)
		}
	}
	o := StartOptions{Run: "run"}
	r, err := s.Start(ctx, first, o)
	if err != nil {
		t.Fatal(err)
	}
	claim := value.String(value.Obj(r["claim"])["id"])
	s = &Store{Root: s.Root, Subject: s.Subject}
	expected := value.MustDigest(first.HookPhase)
	if _, err = s.Start(ctx, changed, o); err == nil {
		t.Fatal("accepted changed hook list")
	}
	if _, err = s.ReconcileHooks(ctx, changed.HookPhase, expected, "reviewed"); err == nil {
		t.Fatal("reconciled active claim")
	}
	if _, err = s.Finish(ctx, changed, claim, []byte("done"), value.Map{"complete": true}, "complete"); err == nil {
		t.Fatal("submitted changed snapshot")
	}
	o.Recover = claim
	recovered, err := s.Start(ctx, first, o)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(value.Obj(recovered["claim"])["id"])
	if _, err = s.Finish(ctx, first, id, []byte("done"), value.Map{"complete": true}, "complete"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReconcileHooks(ctx, changed.HookPhase, "wrong", "reviewed"); err == nil {
		t.Fatal("stale change")
	}
	if _, err = s.ReconcileHooks(ctx, changed.HookPhase, expected, "reviewed"); err != nil {
		t.Fatal(err)
	}
	o.Recover = ""
	if reused, err := s.Start(ctx, changed, o); err != nil || reused["action"] != "reuse" {
		t.Fatal(reused, err)
	}
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	state := value.Obj(value.Obj(m["runs"])["run"])
	if len(value.List(state["cycles"])) != 0 || len(value.Obj(state["retries"])) != 0 {
		t.Fatal(state)
	}
	attempts := value.List(checkEntry(t, s, first)["attempts"])
	if len(attempts) != 2 || !value.Text(value.Obj(attempts[0])["recovery"]) {
		t.Fatal(attempts)
	}
	empty := value.Merge(changed.HookPhase, value.Map{"hooks": []any{}})
	if _, err = s.ReconcileHooks(ctx, empty, value.MustDigest(changed.HookPhase), "all hooks removed"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Start(ctx, changed, o); err == nil {
		t.Fatal("restarted removed hook")
	}
	delete(m, "hook_phases")
	if err = storage.Write(s.Manifest(), m); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Start(ctx, first, o); err == nil {
		t.Fatal("recreated lost snapshot")
	}
}

func TestInvalidatePreservesOriginalAttempts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, spec, _ := testStore(t)
	first := hookCapture(t, spec, "old")
	start, err := s.Start(ctx, first, StartOptions{Run: "run"})
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(value.Obj(start["claim"])["id"])
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Invalidate(ctx, []string{first.Key}, "stopped", "other"); err == nil {
		t.Fatal("wrong claim")
	}
	if err = s.Invalidate(ctx, []string{first.Key, "missing"}, "stopped", id); err == nil {
		t.Fatal("partial invalidation")
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || string(before) != string(after) {
		t.Fatal("denial changed history", err)
	}
	if err = s.Invalidate(ctx, []string{first.Key}, "stopped", id); err != nil {
		t.Fatal(err)
	}
	entry := checkEntry(t, s, first)
	if entry["claim"] != nil || value.Obj(value.List(entry["attempts"])[0])["recovery"] != "stopped" {
		t.Fatal(entry)
	}
	changed := hookCapture(t, spec, "new")
	if _, err = s.ReconcileHooks(ctx, changed.HookPhase, value.MustDigest(first.HookPhase), "checked effects"); err != nil {
		t.Fatal(err)
	}
	if retry, err := s.Start(ctx, changed, StartOptions{Run: "run"}); err != nil || retry["action"] != "invoke" {
		t.Fatal(retry, err)
	}
}
func TestManagedClaimCannotDropChecklist(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	c.Checklist = CompletionChecklist()
	ctx := t.Context()
	r, err := s.Start(ctx, c, StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	claim := value.String(value.Obj(r["claim"])["id"])
	c.Checklist = nil
	if err = s.Invalidate(ctx, []string{c.Key}, "reason", claim); err == nil {
		t.Fatal("invalidated managed claim")
	}
	if _, err = s.Start(ctx, c, StartOptions{Recover: claim}); err == nil {
		t.Fatal("replaced managed claim")
	}
	if _, err = s.Finish(ctx, c, claim, []byte("done"), value.Map{"complete": true}, "complete"); err == nil {
		t.Fatal("dropped managed checklist")
	}
}

func TestInvalidateOrdinaryChecklist(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"active", "completed", "pending", "publication", "damaged"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, s, item, _ := taskDefinitionFixture(t)
			if mode == "publication" {
				value.Obj(value.Obj(item["definition"])["options"])["publication"] = value.Map{"assigned": true, "authorized": true}
			}
			req := value.Map{"tasks": []any{item}, "run": "run", "cycle": "first"}
			batch, err := s.PrepareTasks(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			row := value.Obj(value.List(batch["tasks"])[0])
			c, err := CaptureSpec(ctx, value.Obj(row["assignment"]))
			if err != nil {
				t.Fatal(err)
			}
			id := value.String(value.Obj(row["claim"])["id"])
			recovery := id
			if mode != "active" && mode != "publication" {
				report := checklistReport(true)
				if mode == "pending" {
					delete(report, "checklist")
				}
				if _, err := s.Finish(ctx, c, id, []byte("original"), report, "complete"); err != nil {
					t.Fatal(err)
				}
				recovery = ""
			}
			if mode == "damaged" {
				if err := s.transaction(ctx, func(m value.Map) error {
					entry := value.Obj(value.Obj(m["entries"])[c.Key])
					value.Obj(entry["checklist"])["fingerprint"] = "changed"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.Read()
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Invalidate(ctx, []string{c.Key}, "reason", "wrong"); err == nil {
				t.Fatal("wrong claim accepted")
			}
			err = s.Invalidate(ctx, []string{c.Key}, "repeat after correction", recovery)
			if mode == "publication" || mode == "damaged" {
				if err == nil {
					t.Fatal("invalidated", mode)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s = &Store{s.Root, s.Subject}
			after, err := s.Read()
			if err != nil || !value.Equal(before["runs"], after["runs"]) {
				t.Fatal("budget changed", err)
			}
			entry := value.Obj(value.Obj(after["entries"])[c.Key])
			prior := value.Obj(value.Obj(before["entries"])[c.Key])
			attempt := value.Obj(value.List(entry["attempts"])[0])
			if entry["claim"] != nil || entry["checklist"] != nil || !value.Equal(attempt["checklist"], prior["checklist"]) || !value.Equal(entry["result"], prior["result"]) || attempt["invalidation_reason"] != "repeat after correction" {
				t.Fatal(entry)
			}
			req["tasks"] = []any{value.Map{"key": c.Key}}
			if _, err := s.PrepareTasks(ctx, req); err == nil {
				t.Fatal("same cycle replay without retry")
			}
			req["cycle"] = "second"
			restarted, err := s.PrepareTasks(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			next := value.Obj(value.List(restarted["tasks"])[0])
			if next["action"] != "invoke" || next["checklist"] == nil {
				t.Fatal(next)
			}
			replay, err := s.PrepareTasks(ctx, req)
			if err != nil || value.Obj(value.List(replay["tasks"])[0])["action"] != "recover_required" {
				t.Fatal(replay, err)
			}
		})
	}
}
