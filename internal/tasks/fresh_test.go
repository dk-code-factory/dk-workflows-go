package tasks

import (
	"context"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFreshBypassesOnlyCompletedResult(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _, c := testStore(t)
	first, err := s.Start(ctx, c, StartOptions{Run: "run", Cycle: "1"})
	if err != nil {
		t.Fatal(err)
	}
	claim := value.String(value.Obj(first["claim"])["id"])
	if got, err := s.Start(ctx, c, StartOptions{Fresh: true}); err != nil || got["action"] != "recover_required" {
		t.Fatalf("fresh bypassed active claim: %v %v", got, err)
	}
	if _, err = s.Finish(ctx, c, claim, []byte("original"), value.Map{"complete": true, "findings": []any{}}, "complete"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Start(ctx, c, StartOptions{Run: "run", Cycle: "1"}); err != nil || got["action"] != "reuse" {
		t.Fatalf("unchanged result not reused: %v %v", got, err)
	}
	if _, err := s.Start(ctx, c, StartOptions{Fresh: true, Run: "run", Cycle: "1"}); err == nil {
		t.Fatal("fresh bypassed same-cycle retry requirement")
	}
	got, err := s.Start(ctx, c, StartOptions{Fresh: true, Run: "run", Cycle: "1", Retry: true})
	if err != nil || got["action"] != "invoke" {
		t.Fatalf("explicit fresh retry did not invoke: %v %v", got, err)
	}
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	state := value.Obj(value.Obj(m["runs"])["run"])
	if value.Int(value.Obj(state["retries"])["1:"+c.Key]) != 1 {
		t.Fatal("fresh retry did not reserve retained budget", state)
	}
	if _, err := s.Start(ctx, c, StartOptions{Fresh: true, Run: "run", Cycle: "1", Retry: true, Recover: value.String(value.Obj(got["claim"])["id"])}); err == nil {
		t.Fatal("fresh recovery bypassed exhausted retry budget")
	}
}
