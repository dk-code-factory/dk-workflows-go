package main

import (
	"bytes"
	"io"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestTaskSpecCommand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	loader := config.Loader{Locations: loc}
	repo := "github.com/owner/repo"
	path, err := loader.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(path, value.Map{"processes": value.Map{"pr-fix": value.Map{"coordinator": "example:inspect", "finalizers": []any{"example:inspect"}, "hooks": value.Map{"after_cycle": []any{"example:inspect"}}}}}); err != nil {
		t.Fatal(err)
	}
	def := filepath.Join(dir, "definition.json")
	opts := filepath.Join(dir, "options.json")
	if err = storage.Write(opts, value.Map{"reviewers": []any{"example:inspect"}}); err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(def, value.Map{"skill_identity": "example:inspect", "resources": value.Map{"policy": opts}, "responsibility": "inspect", "assigned_instructions": "Review the change."}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"finalizer-plan"}, {"spec"}, {"invocation-spec", "--process", "pr-fix"}, {"hook-spec", "--run", "r", "--cycle", "c", "--phase", "after_cycle", "--index", "0"}, {"finalizer-spec", "--run", "r", "--finalizer", "example:inspect"}, {"skill-spec", "--skill", "dk-workflows:dk-pr-reviewers-run", "--kind", "reviewers", "--index", "0", "--options", opts}} {
		var out bytes.Buffer
		flags := []string{"--pr", "https://github.com/owner/repo/pull/1", "--directory", dir}
		if args[0] != "finalizer-plan" {
			flags = append(flags, "--definition", def)
		}
		if err = command(t.Context(), append(append([]string{"task"}, args...), flags...), &out, io.Discard, loc); err != nil || !bytes.Contains(out.Bytes(), []byte("example:inspect")) {
			t.Fatal(args, err, out.String())
		}
	}
}
