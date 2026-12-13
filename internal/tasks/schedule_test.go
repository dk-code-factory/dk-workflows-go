package tasks

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestScheduledPhaseReopensAcrossSourceChanges(t *testing.T) {
	t.Parallel()
	s, spec, c := testStore(t)
	ctx := context.Background()
	options := StartOptions{Run: "run-1", Cycle: "cycle-1", OnceIdentity: "governing-assignment"}
	first, err := s.Start(ctx, c, options)
	if err != nil {
		t.Fatal(err)
	}
	claim := value.String(value.Obj(first["claim"])["id"])
	if _, err = s.Finish(ctx, c, claim, []byte("original phase result"), value.Map{"complete": true}, "complete"); err != nil {
		t.Fatal(err)
	}
	// Changing source and cycle must not repeat a completed once-per-run phase,
	// even with ordinary cache reuse disabled and --fresh selected.
	spec["options"] = value.Map{"source_revision": 2}
	spec["cacheable"] = false
	changed, err := CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	reopened := &Store{s.Root, s.Subject}
	options.Cycle, options.Fresh = "cycle-2", true
	second, err := reopened.Start(ctx, changed, options)
	if err != nil || second["action"] != "once_complete" {
		t.Fatal(second, err)
	}
	options.OnceIdentity = "changed-settings"
	if _, err = reopened.Start(ctx, changed, options); err == nil || !strings.Contains(err.Error(), "assignment changed") {
		t.Fatal("changed assignment silently reused", err)
	}
	options.OnceIdentity, options.Run = "governing-assignment", "run-2"
	if _, err = reopened.Start(ctx, changed, options); err == nil {
		t.Fatal("cross-run phase entry accepted")
	}
	// Corrupt original evidence: fail without replacing or rerunning it.
	options.Run = "run-1"
	if err = storage.Atomic(value.String(second["result"]), []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.Start(ctx, changed, options); err == nil {
		t.Fatal("damaged phase evidence accepted")
	}
}

func TestScheduledPhasePartialRecoveryPreservesSibling(t *testing.T) {
	t.Parallel()
	s, spec, completed := testStore(t)
	ctx := context.Background()
	options := StartOptions{Run: "run", Cycle: "cycle", OnceIdentity: "assignment"}
	first, err := s.Start(ctx, completed, options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Finish(ctx, completed, value.String(value.Obj(first["claim"])["id"]), []byte("completed sibling"), value.Map{"complete": true}, "complete"); err != nil {
		t.Fatal(err)
	}
	value.Obj(spec["task"])["id"] = "other-reviewer"
	pending, err := CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	active, err := s.Start(ctx, pending, options)
	if err != nil {
		t.Fatal(err)
	}
	reopened := &Store{s.Root, s.Subject}
	if got, err := reopened.Start(ctx, completed, options); err != nil || got["action"] != "once_complete" {
		t.Fatal(got, err)
	}
	if got, err := reopened.Start(ctx, pending, options); err != nil || got["action"] != "recover_required" {
		t.Fatal(got, err)
	}
	options.Recover = value.String(value.Obj(active["claim"])["id"])
	if got, err := reopened.Start(ctx, pending, options); err != nil || got["action"] != "invoke" {
		t.Fatal(got, err)
	}
}
