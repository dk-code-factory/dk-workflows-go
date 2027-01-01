package scheduler

import (
	"errors"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCoordinateIndependentChildren(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	s := open(t, loc)
	child := func(repo string, after ...string) Child {
		in := spec(repo)
		in.Repository = repo
		in.Policy = value.MustDigest(repo)
		return Child{Spec: in, After: after}
	}
	const a, b, c = "github.com/o/a", "github.com/o/b", "github.com/o/c"
	if _, err := s.Coordinate(ctx, "invalid", []Child{child(a), child(b, c)}); err == nil {
		t.Fatal("forward dependency")
	}
	if jobs, err := s.List(ctx, 0, 100); err != nil || len(jobs) > 0 {
		t.Fatal("partial admission", jobs, err)
	}
	children := []Child{child(a), child(b), child(c, b)}
	id, err := s.Coordinate(ctx, "abc", children)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.Coordinate(ctx, "abc", children); err != nil || again != id {
		t.Fatal(again, err)
	}
	children[1].Spec.Priority = 1
	if _, err = s.Coordinate(ctx, "abc", children); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	first, err := s.Claim(ctx)
	if err != nil || first.Repository != a {
		t.Fatal(first, err)
	}
	second, err := s.Claim(ctx)
	if err != nil || first.Spec.Policy == second.Spec.Policy || second.Repository != b {
		t.Fatal(second, err)
	}
	if err = s.Finish(ctx, second, "failed"); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, first, "succeeded"); err != nil {
		t.Fatal(err)
	}
	reopened := open(t, loc)
	result, err := reopened.Parent(ctx, id)
	if err != nil || result["complete"] != false || result["state"] != "partial" || result["completed"] != 1 || result["blocked"] != 2 {
		t.Fatal(result, err)
	}
	if _, err = reopened.Claim(ctx); !errors.Is(err, ErrIdle) {
		t.Fatal(err)
	}
}
func TestCoordinateMergeDependency(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := open(t, storage.Locations{Home: t.TempDir()})
	a, b := spec("one"), spec("two")
	a.PR = 9
	b.Repository = "github.com/o/other"
	id, err := s.Coordinate(ctx, "release", []Child{{Spec: a, RequireMerge: true}, {Spec: b, After: []string{a.Repository}}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Bind(ctx, c, tasks.ID()); err != nil {
		t.Fatal(err)
	}
	if err = s.TrackPull(ctx, c, 9); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, c, "succeeded"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Claim(ctx); !errors.Is(err, ErrIdle) {
		t.Fatal("started before merge")
	}
	result, err := s.Parent(ctx, id)
	if err != nil || result["completed"] != 0 || value.Obj(value.List(result["children"])[0])["state"] != "awaiting_merge" {
		t.Fatal(result, err)
	}
	if err = s.SaveMerge(ctx, a.Repository, 9, value.Map{"pr": "https://github.com/o/r/pull/9", "head": "head", "commit": "commit"}); err != nil {
		t.Fatal(err)
	}
	next, err := s.Claim(ctx)
	if err != nil || next.Repository != b.Repository {
		t.Fatal(next, err)
	}
	if err = s.Finish(ctx, next, "succeeded"); err != nil {
		t.Fatal(err)
	}
	result, err = s.Parent(ctx, id)
	if err != nil || result["complete"] != true || result["completed"] != 2 {
		t.Fatal(result, err)
	}
}
