package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestExplicitDependenciesKeepDurableOutcomesAndDefaultHistory(t *testing.T) {
	t.Parallel()
	for _, selective := range []bool{false, true} {
		var received []int
		e := Engine{Worker: workerFunc(func(_ context.Context, r Request) (Outcome, error) {
			received = append(received, len(value.List(r.Inputs["previous"])))
			return Outcome{Complete: true, Report: value.Map{"custom": r.ID}}, nil
		})}
		if selective {
			e.Dependencies = func(_ Request, prior []Outcome) ([]Outcome, error) {
				if len(prior) > 1 {
					return prior[len(prior)-1:], nil
				}
				return prior, nil
			}
		}
		groups := [][]config.Invocation{{{Skill: "test:a", Role: "reviewer", Required: true}}, {{Skill: "test:b", Role: "verifier", Required: true}}, {{Skill: "test:c", Role: "implementation", Required: true}}}
		out, err := e.groups(context.Background(), Request{ID: "run"}, groups, nil)
		wantLast := 2
		if selective {
			wantLast = 1
		}
		if err != nil || len(out) != 3 || received[0] != 0 || received[1] != 1 || received[2] != wantLast || out[0].Report["custom"] != "run/0" {
			t.Fatal(selective, out, received, err)
		}
	}
}

func TestDependencySelectionFailureDoesNotSubmitLeaf(t *testing.T) {
	t.Parallel()
	called := false
	e := Engine{
		Dependencies: func(Request, []Outcome) ([]Outcome, error) { return nil, errors.New("bad dependency contract") },
		Worker: workerFunc(func(context.Context, Request) (Outcome, error) {
			called = true
			return Outcome{Complete: true}, nil
		}),
	}
	out, err := e.groups(context.Background(), Request{ID: "run"}, [][]config.Invocation{{{Skill: "test:a", Role: "reviewer", Required: true}}}, nil)
	if err == nil || called || len(out) != 1 || out[0].Complete || out[0].ID != "run/0" {
		t.Fatal(out, err, called)
	}
}
