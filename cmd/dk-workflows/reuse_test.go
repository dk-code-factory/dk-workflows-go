package main

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestTaskStartFreshFlagReachesRetainedStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	dir := t.TempDir()
	resource := filepath.Join(dir, "instructions")
	if err := storage.Atomic(resource, []byte("Inspect pinned input")); err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"repository": "github.com/o/r", "pr": "https://github.com/o/r/pull/1", "task": value.Map{"id": "inspect-input", "instructions": "Inspect supplied input"}, "skill": value.Map{"identity": "example:inspect", "resources": value.Map{"instructions": resource}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": true, "governing_inputs_complete": true}
	path := filepath.Join(dir, "spec.json")
	if err := storage.Write(path, spec); err != nil {
		t.Fatal(err)
	}
	capture, err := tasks.CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	store, err := tasks.New(loc, "github.com/o/r", "https://github.com/o/r/pull/1", dir)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Start(ctx, capture, tasks.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Finish(ctx, capture, value.String(value.Obj(first["claim"])["id"]), []byte("original"), value.Map{"complete": true, "findings": []any{}}, "complete"); err != nil {
		t.Fatal(err)
	}
	for _, fresh := range []bool{false, true} {
		args := []string{"task", "start", "--spec", path, "--directory", dir}
		expect := "reuse"
		if fresh {
			args = append(args, "--fresh")
			expect = "invoke"
		}
		var out, diagnostics bytes.Buffer
		if err := command(ctx, args, &out, &diagnostics, loc); err != nil {
			t.Fatal(err, diagnostics.String())
		}
		got, err := value.Object(out.Bytes())
		if err != nil || got["action"] != expect {
			t.Fatalf("fresh=%v: %v %v", fresh, got, err)
		}
	}
}
