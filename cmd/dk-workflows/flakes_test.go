package main

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/ci"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFlakesStatus(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	const repo = "github.com/o/r"
	reg, err := ci.OpenRegistry(loc, dir, repo)
	if err != nil {
		t.Fatal(err)
	}
	failure := value.Map{"repo": repo, "head": strings.Repeat("a", 40), "workflow": "test.yml", "job": "unit", "test": "Z", "signature": "timeout", "run_id": 1, "attempt": 1, "job_id": 2, "url": "https://github.com/o/r/actions/runs/1/job/2", "completed_at": "2026-01-01T00:00:00Z", "outcome": "fail", "complete": true}
	if err := reg.Save(t.Context(), []any{failure, value.Merge(failure, value.Map{"attempt": 2}), value.Merge(failure, value.Map{"test": "A"})}); err != nil {
		t.Fatal(err)
	}
	check := func(action string, args ...string) (value.Map, error) {
		var out bytes.Buffer
		if err := command(t.Context(), append([]string{"ci", "flakes", action, "--repo", repo, "--cwd", dir}, args...), &out, io.Discard, loc); err != nil {
			return nil, err
		}
		return value.Object(out.Bytes())
	}
	full, err := check("status")
	if err != nil || full["stored_only"] != true || len(value.List(full["unlinked_candidates"])) != 3 {
		t.Fatal(full, err)
	}
	page, err := check("status", "--compact", "--limit", "1")
	if err != nil || value.Int(page["total"]) != 2 || value.Int(page["next_offset"]) != 1 || value.Obj(value.List(page["entries"])[0])["test"] != "A" {
		t.Fatal(page, err)
	}
	last, err := check("status", "--compact", "--offset", "1")
	if err != nil || last["next_offset"] != nil || value.Obj(value.List(last["entries"])[0])["test"] != "Z" {
		t.Fatal(last, err)
	}
	if _, err := check("show", "--workflow", "test.yml"); err == nil {
		t.Fatal("missing test context")
	}
	if _, err := check("list", "--limit", "0"); err == nil {
		t.Fatal("invalid page size")
	}
}
