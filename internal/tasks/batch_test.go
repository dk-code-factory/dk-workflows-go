package tasks

import (
	"os"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestBatchRecoveryAndBudgetRollback(t *testing.T) {
	t.Parallel()
	s, spec, first := testStore(t)
	ctx := t.Context()
	value.Obj(spec["task"])["id"] = "second"
	second, err := CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	captures := []Capture{first, second}
	o := StartOptions{Run: "run", CIRerun: true, Head: "head", Limits: value.Map{"ci_reruns_per_head": 1}}
	if _, err = s.StartBatch(ctx, captures, o, nil); err == nil {
		t.Fatal("accepted overspending batch")
	}
	if m, err := s.Read(); err != nil || len(value.Obj(m["entries"])) != 0 || len(value.Obj(m["runs"])) != 0 {
		t.Fatal("left partial state", m, err)
	}
	o = StartOptions{Run: "run", Cycle: "one"}
	started, err := s.Start(ctx, first, o)
	if err != nil {
		t.Fatal(err)
	}
	id := value.String(value.Obj(started["claim"])["id"])
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []value.Map{{first.Key: "wrong"}, {second.Key: id}, {"unknown": id}} {
		if _, err = s.StartBatch(ctx, captures, o, bad); err == nil {
			t.Fatal(bad)
		}
	}
	if _, err = s.StartBatch(ctx, []Capture{first, first}, o, nil); err == nil {
		t.Fatal("duplicate keys")
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || string(before) != string(after) {
		t.Fatal("partial recovery", err)
	}
	batch, err := s.StartBatch(ctx, captures, o, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := value.List(batch["tasks"])
	if len(value.List(batch["unfinished"])) != 2 || len(rows) != 2 || value.Obj(rows[0])["action"] != "recover_required" || value.Obj(rows[1])["action"] != "invoke" {
		t.Fatal(batch)
	}
	s = &Store{s.Root, s.Subject}
	replay, err := s.StartBatch(ctx, captures, o, nil)
	if err != nil || !value.Equal(replay["unfinished"], batch["unfinished"]) {
		t.Fatal(replay, err)
	}
	resumed, err := s.StartBatch(ctx, captures, o, value.Map{first.Key: id})
	if err != nil {
		t.Fatal(err)
	}
	rows = value.List(resumed["tasks"])
	if value.Obj(rows[0])["action"] != "invoke" || value.Obj(rows[1])["action"] != "recover_required" {
		t.Fatal(resumed)
	}
	if len(value.List(checkEntry(t, s, first)["attempts"])) != 2 || len(value.List(checkEntry(t, s, second)["attempts"])) != 1 {
		t.Fatal("wrong task recovered")
	}
}

func TestBatchOriginalBudgetOwner(t *testing.T) {
	t.Parallel()
	pr, owner, spec, id := developmentBudgetFixture(t)
	ctx := t.Context()
	captures := []Capture{developmentBudgetCapture(t, spec, "first"), developmentBudgetCapture(t, spec, "second")}
	o := StartOptions{Run: id, CIRepair: true, Limits: value.Map{"ci_repairs_per_cycle": 1}}
	original, err := os.ReadFile(owner.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pr.StartBatch(ctx, captures, o, nil); err == nil {
		t.Fatal("overdrawn batch")
	}
	after, err := os.ReadFile(owner.Manifest())
	if err != nil || string(original) != string(after) {
		t.Fatal("debited owner on denial", err)
	}
	o.Limits["ci_repairs_per_cycle"] = 2
	if _, err = pr.StartBatch(ctx, captures, o, nil); err != nil {
		t.Fatal(err)
	}
	m, err := owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	if value.Int(value.Obj(value.Obj(value.Obj(m["runs"])[id])["ci_repairs"])["0"]) != 2 {
		t.Fatal("wrong spending")
	}
	if _, err = pr.StartBatch(ctx, captures, o, nil); err != nil {
		t.Fatal(err)
	}
}
