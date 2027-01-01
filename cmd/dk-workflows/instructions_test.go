package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

func TestInstructionShow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("private guide"), 0600); err != nil {
		t.Fatal(err)
	}
	call := func(sub string, extra ...string) (string, error) {
		var out, log bytes.Buffer
		err := command(t.Context(), append([]string{"instructions", sub, "--checkout", dir, "--repository", "github.com/o/r"}, extra...), &out, &log, loc)
		return out.String(), err
	}
	show, err := call("show")
	if err != nil || !strings.Contains(show, `"status": "ready"`) || !strings.Contains(show, "AGENTS.md") || strings.Contains(show, "private guide") {
		t.Fatal(show, err)
	}
	if list, err := call("list"); err != nil || list != show {
		t.Fatal(list, err)
	}
	if _, err := call("show", "--discovery"); err == nil {
		t.Fatal("unexpected discovery")
	}
	if read, err := call("read", "--source", "AGENTS.md"); err != nil || !strings.Contains(read, "private guide") {
		t.Fatal(read, err)
	}
	if err := os.Symlink("missing", filepath.Join(dir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	blocked, err := call("show")
	if err == nil || !strings.Contains(blocked, `"status": "blocked"`) {
		t.Fatal(blocked, err)
	}
	if list, err := call("list"); err != nil || list != blocked {
		t.Fatal(list, err)
	}
}
