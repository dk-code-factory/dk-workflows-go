package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestNextActionsCommand(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	loc := storage.Locations{Home: root, Env: func(name string) string { return filepath.Join(root, name) }}
	path := filepath.Join(root, "request.json")
	req := value.Map{"run": "fresh", "skill": "dk-workflows:dk-pr-reviewers-run", "options": value.Map{"reviewers": []any{value.Map{"skill": "example:inspect", "instructions": "private prompt"}}}}
	if err := storage.Write(path, req); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if err := command(t.Context(), []string{"task", "next-actions", "--repository", "github.com/o/r", "--pr", "https://github.com/o/r/pull/1", "--input", path, "--directory", t.TempDir()}, &out, &stderr, loc); err != nil {
		t.Fatal(err, stderr.String())
	}
	result, err := value.Object(out.Bytes())
	if err != nil || result["readiness_established"] != false || strings.Contains(out.String(), "private prompt") || !strings.Contains(out.String(), "definition_required") {
		t.Fatal(err, out.String())
	}
}
