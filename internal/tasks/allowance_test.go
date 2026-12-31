package tasks

import (
	"os"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestReviewBudgetContinuation(t *testing.T) {
	t.Parallel()
	s, spec, _ := testStore(t)
	ctx := t.Context()
	value.Obj(spec["options"])["process_limits"] = value.Map{"review_cycles": 1, "retries_per_task": 0, "ci_reruns_per_head": 1}
	c, err := CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	grant := value.Map{"request_id": "request", "authorization": "Allow one additional review cycle", "source": "conversation:1", "cycles": 1}
	if _, err = s.ContinueRun(ctx, "run", grant); err == nil {
		t.Fatal("created new run")
	}
	start := func(o StartOptions) {
		t.Helper()
		o.Run = "run"
		r, err := s.Start(ctx, c, o)
		if err != nil || r["action"] != "invoke" {
			t.Fatal(r, err)
		}
		if _, err = s.Finish(ctx, c, value.String(value.Obj(r["claim"])["id"]), []byte("incomplete"), value.Map{"complete": false}, "incomplete"); err != nil {
			t.Fatal(err)
		}
	}
	start(StartOptions{CIRerun: true, Head: "head"})
	if _, err = s.ContinueRun(ctx, "run", grant); err == nil {
		t.Fatal("early grant")
	}
	start(StartOptions{Cycle: "a", Limits: value.Map{"review_cycles": 5}})
	deny := func(o StartOptions) {
		t.Helper()
		o.Run = "run"
		if _, err := s.Start(ctx, c, o); err == nil {
			t.Fatal("admitted", o)
		}
	}
	deny(StartOptions{Cycle: "b"})
	deny(StartOptions{Cycle: "a", Retry: true})
	r, err := s.ContinueRun(ctx, "run", grant)
	if err != nil || r["action"] != "continued" || value.Int(value.Obj(r["review_budget"])["remaining"]) != 1 {
		t.Fatal(r, err)
	}
	s = &Store{Root: s.Root, Subject: s.Subject}
	start(StartOptions{Cycle: "b"})
	deny(StartOptions{CIRerun: true, Head: "head"})
	deny(StartOptions{Cycle: "c"})
	deny(StartOptions{Cycle: "a", Retry: true})
	replay, err := s.ContinueRun(ctx, "run", grant)
	if err != nil || replay["action"] != "reuse" || !value.Equal(replay["allowance"], r["allowance"]) || value.Int(value.Obj(replay["review_budget"])["remaining"]) != 0 {
		t.Fatal(replay, err)
	}
	before, err := os.ReadFile(s.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []value.Map{{"request_id": " "}, {"source": ""}, {"cycles": 2}, {"authorization": "changed"}, {"cycles": 6}, {"cycles": 1.5}, {"other": true}} {
		if _, err = s.ContinueRun(ctx, "run", value.Merge(grant, change)); err == nil {
			t.Fatal(change)
		}
	}
	after, err := os.ReadFile(s.Manifest())
	if err != nil || string(before) != string(after) {
		t.Fatal("changed denied grant", err)
	}
}

func TestBudgetRejectsDamagedAllowances(t *testing.T) {
	t.Parallel()
	for _, bad := range []value.Map{{"review_allowances": "bad"}, {"review_allowances": nil}, {"limits": false}, {"limits": nil}, {"limits": value.Map{"review_cycles": 6}}, {"cycles": []any{"a", "a"}}, {"cycles": []any{" "}}, {"review_allowances": []any{value.Map{"request_id": " ", "authorization": "yes", "source": "user", "cycles": 1, "previous_limit": 5, "cycle_limit": 6}}}} {
		if _, err := ReviewBudget(value.Merge(value.Map{"cycles": []any{}}, bad)); err == nil {
			t.Fatal(bad)
		}
	}
	s, spec, c := testStore(t)
	for _, v := range []any{true, "1", -1, 1.2, 2, nil} {
		limits := value.Map{"retries_per_task": v}
		value.Obj(spec["options"])["process_limits"] = limits
		if _, err := CaptureSpec(t.Context(), spec); err == nil {
			t.Fatal("captured invalid limits", limits)
		}
		if _, err := s.Start(t.Context(), c, StartOptions{Run: "a", Limits: limits}); err == nil {
			t.Fatal("accepted invalid limits", limits)
		}
	}
}

func TestDevelopmentBudgetContinuationOwner(t *testing.T) {
	t.Parallel()
	pr, owner, spec, id := developmentBudgetFixture(t)
	ctx := t.Context()
	c := developmentBudgetCapture(t, spec, "first")
	if _, err := pr.Start(ctx, c, StartOptions{Run: id, Cycle: "one", Limits: value.Map{"review_cycles": 1}}); err != nil {
		t.Fatal(err)
	}
	request := value.Map{"request_id": "request", "source": "message", "authorization": "Allow one additional cycle", "cycles": 1}
	if _, err := pr.ContinueRun(ctx, "another", request); err == nil {
		t.Fatal("wrong run")
	}
	result, err := pr.ContinueRun(ctx, id, request)
	if err != nil || result["manifest"] != owner.Manifest() {
		t.Fatal(result, err)
	}
	if _, err = pr.Start(ctx, developmentBudgetCapture(t, spec, "second"), StartOptions{Run: id, Cycle: "two"}); err != nil {
		t.Fatal(err)
	}
	replay, err := owner.ContinueRun(ctx, id, request)
	if err != nil || replay["action"] != "reuse" || value.Int(value.Obj(replay["review_budget"])["remaining"]) != 0 {
		t.Fatal(replay, err)
	}
}

func TestConcurrentBudgetContinuation(t *testing.T) {
	t.Parallel()
	s, _, c := testStore(t)
	ctx := t.Context()
	if _, err := s.Start(ctx, c, StartOptions{Run: "run", Cycle: "first", Limits: value.Map{"review_cycles": 1}}); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		reply value.Map
		err   error
	}
	results := make(chan outcome, 6)
	for range cap(results) {
		go func() {
			reopened := &Store{Root: s.Root, Subject: s.Subject}
			reply, err := reopened.ContinueRun(ctx, "run", value.Map{"request_id": "same", "source": "user:1", "authorization": "Five more cycles"})
			results <- outcome{reply, err}
		}()
	}
	actions := map[string]int{}
	var failure error
	for range cap(results) {
		result := <-results
		if result.err != nil {
			failure = result.err
		}
		actions[value.String(result.reply["action"])]++
	}
	if failure != nil || actions["continued"] != 1 || actions["reuse"] != 5 {
		t.Fatal(actions, failure)
	}
	m, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	budget, err := ReviewBudget(value.Obj(value.Obj(m["runs"])["run"]))
	if err != nil || value.Int(budget["remaining"]) != 5 {
		t.Fatal(budget, err)
	}
}
