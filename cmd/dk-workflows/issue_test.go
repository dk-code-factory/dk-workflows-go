package main

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestIssueCLIContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx := t.Context()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--no-gpg-sign", "--allow-empty", "-qm", "test"}} {
		if _, err := tasks.Git(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	loc := storage.Locations{Home: root, Env: func(k string) string { return filepath.Join(root, k) }}
	var out, stderr bytes.Buffer
	args := []string{"issue", "context", "--directory", dir, "--repository", "github.com/o/r"}
	if err := command(ctx, args, &out, &stderr, loc); err != nil {
		t.Fatal(err, stderr.String())
	}
	result, err := value.Object(out.Bytes())
	if err != nil || !value.Text(result["context"]) || result["repository"] != "github.com/o/r" {
		t.Fatal(result, err)
	}
	if err := command(ctx, append(args, "--pr", "https://github.com/o/r/pull/3"), &out, &stderr, loc); err == nil {
		t.Fatal("accepted PR scope")
	}
}
