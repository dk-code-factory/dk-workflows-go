package tasks

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestInspectSpec(t *testing.T) {
	t.Parallel()
	ctx, s, item, _ := taskDefinitionFixture(t)
	loader := ctx.Value(taskPolicyKey{}).(taskPolicy).loader
	repo := value.String(s.Subject["repository"])
	path, err := loader.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	plan := []any{"example:inspect", value.Map{"parallel": []any{"example:second", "example:inspect"}}}
	row := value.Map{"coordinator": "example:inspect", "tasks": value.Map{"inspect": "example:inspect"}, "finalizers": plan, "hooks": value.Map{"before_cycle": []any{"example:inspect"}}}
	if err = storage.Write(path, value.Map{"processes": value.Map{"pr-fix": row}}); err != nil {
		t.Fatal(err)
	}
	got, err := FinalizerPlan(loader, repo, "", "pr-fix")
	if err != nil || !value.Equal(got["groups"], []any{[]any{"example:inspect"}, []any{"example:second", "example:inspect"}}) || !value.Equal(got["sources"], []any{path}) {
		t.Fatal(got, err)
	}
	before, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, sel := range []value.Map{{}, {"kind": "invocation", "process": "pr-fix", "selection": "coordinator"}, {"kind": "invocation", "process": "pr-fix", "selection": "task", "task": "inspect"}, {"kind": "hook", "index": 0, "run": "run", "cycle": "one", "phase": "before_cycle"}, {"kind": "finalizer", "index": 2, "run": "run"}, {"kind": "skill", "skill": "dk-workflows:dk-pr-reviewers-run", "selection": "reviewers", "options": value.Map{"reviewers": []any{"example:inspect"}}, "index": 0}} {
		spec, err := s.InspectSpec(ctx, value.Merge(item, sel))
		if err != nil {
			t.Fatal(sel, err)
		}
		if sel["kind"] == "finalizer" && value.Int(value.Obj(value.Obj(spec["options"])["finalization"])["ordinal"]) != 1 {
			t.Fatal(spec)
		}
	}
	for _, sel := range []value.Map{{"kind": "hook", "index": 0, "run": "run", "phase": "before_cycle"}, {"kind": "finalizer", "run": "run", "finalizer": "example:inspect"}, {"kind": "finalizer", "run": "run", "finalizer": "example:second", "index": 1}, {"kind": "invocation", "process": "pr-fix", "selection": "coordinator", "index": 0}} {
		if _, err = s.InspectSpec(ctx, value.Merge(item, sel)); err == nil {
			t.Fatal(sel)
		}
	}
	after, err := s.Read()
	if err != nil || !value.Equal(before, after) {
		t.Fatal(after, err)
	}
}
