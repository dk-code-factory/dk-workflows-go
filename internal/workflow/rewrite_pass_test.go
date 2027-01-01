package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRewritePassLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Fixture", "-c", "user.email=f@example.invalid", "commit", "--no-gpg-sign", "--allow-empty", "-qm", "Base"}} {
		if _, err := tasks.Git(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	head, err := gitstate.Resolve(ctx, dir, "HEAD", "commit")
	if err != nil {
		t.Fatal(err)
	}
	l := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	e := &Engine{Config: l, Repository: "github.com/o/r", Concurrency: 1}
	r := Runtime{Directory: dir, Engine: e, Repository: e.Repository}
	path, err := l.ScopePath(e.Repository)
	if err != nil {
		t.Fatal(err)
	}
	scope := gitstate.CommitScope{Task: "prepare", Assessment: value.Map{"key": "primary"}}
	inputs := value.Map{"whole_series": value.Map{"base": head, "head": head, "commits": []any{}}}
	groups := []gitstate.RewriteGroup{{Message: "Original"}}
	calls := 0
	e.Worker = workerFunc(func(_ context.Context, child Request) (Outcome, error) {
		calls++
		next := value.List(value.Clone(child.Inputs["proposal"]))
		value.Obj(next[0])["message"] = "Updated"
		return Outcome{Complete: true, NativeEvidence: value.Map{"fixture": true}, Report: value.Map{"complete": true, "reason": "Improve clarity", "proposal_digest": child.Inputs["proposal_digest"], "outcome": "revise", "rewrite_groups": next}}, nil
	})
	for _, limit := range []int{1, 2} {
		if err = storage.Write(path, value.Map{"skill_defaults": value.Map{splitSkill: value.Map{"options": value.Map{"max_passes": limit}}}}); err != nil {
			t.Fatal(err)
		}
		got, _, err := r.reviewRewrite(ctx, Request{ID: "test"}, scope, inputs, groups)
		if limit == 1 && (err != nil || calls != 0 || !value.Equal(got, groups)) {
			t.Fatal(got, err, calls)
		}
		if limit == 2 && (err == nil || !strings.Contains(err.Error(), "pass limit") || calls != 1) {
			t.Fatal(got, err, calls)
		}
	}
}

func TestRewritePassDisposition(t *testing.T) {
	t.Parallel()
	groups := []gitstate.RewriteGroup{{Message: "Original"}}
	report := value.Map{"complete": true, "reason": "Satisfies policy", "proposal_digest": "bound", "outcome": "unchanged", "boundary_reasons": []any{"One coherent change"}}
	if _, done, err := gitstate.CheckRewritePass(groups, "bound", report); err != nil || !done {
		t.Fatal(err)
	}
	for _, bad := range []value.Map{{"proposal_digest": "stale"}, {"outcome": "revise", "rewrite_groups": value.Clone(groups)}, {"rewrite_groups": value.Clone(groups)}, {"boundary_reasons": []any{}}, {"concerns": []any{"unresolved"}}} {
		if _, _, err := gitstate.CheckRewritePass(groups, "bound", value.Merge(report, bad)); err == nil {
			t.Fatal(bad)
		}
	}
}
