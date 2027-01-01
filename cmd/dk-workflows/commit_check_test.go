package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

func TestCommitCheck(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	loc := storage.Locations{Home: t.TempDir(), Env: func(string) string { return "" }}
	draft, options := filepath.Join(dir, "message"), filepath.Join(dir, "options.json")
	if err := os.WriteFile(draft, []byte("short\r\n\r\n界界界界界界"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(options, []byte(`{"max_line_length":5}`), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := command(t.Context(), append([]string{"commit", "check", "--cwd", dir, "--file", draft, "--options", options}, args...), &out, io.Discard, loc)
		return out.String(), err
	}
	if _, err := check(); err == nil || !strings.Contains(err.Error(), "line 3 has 6 characters") {
		t.Fatal(err)
	}
	if out, err := check("--max-length", "6"); err != nil || !strings.Contains(out, "validated 1 commit message; all lines are at most 6 characters") {
		t.Fatal(out, err)
	}
	for _, args := range [][]string{{"--max-length", "0"}, {"--base", "HEAD"}, {"--repository", "github.com/o/r", "--pr", "https://github.com/x/y/pull/1"}} {
		if _, err := check(args...); err == nil {
			t.Fatal(args)
		}
	}
}
