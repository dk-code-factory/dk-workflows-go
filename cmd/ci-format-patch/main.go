// ci-format-patch runs in CI and emits exact source-bound replacements without
// changing the checkout. The development runner applies them as managed effects.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	head, err := tasks.Git(ctx, ".", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	tree, err := tasks.Git(ctx, ".", "rev-parse", "HEAD^{tree}")
	if err != nil {
		return err
	}
	paths, err := tasks.Git(ctx, ".", "ls-files", "-z", "*.go")
	if err != nil {
		return err
	}
	effects := []any{}
	for _, raw := range bytes.Split(paths, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		path := string(raw)
		info, err := os.Lstat(filepath.FromSlash(path))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > 8<<20 {
			return fmt.Errorf("unsupported formatter source: %s", path)
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		formatted, err := format.Source(source)
		if err != nil {
			return err
		}
		if bytes.Equal(source, formatted) {
			continue
		}
		effects = append(effects, value.Map{"kind": "modify", "path": path, "expected_sha256": value.Hash(source), "expected_mode": uint32(info.Mode().Perm()), "content": string(formatted), "mode": uint32(info.Mode().Perm())})
	}
	patch := value.Map{"version": 1, "head": string(bytes.TrimSpace(head)), "tree": string(bytes.TrimSpace(tree)), "effects": effects}
	data, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	if len(data) > 1<<20 || len(effects) > 64 {
		return fmt.Errorf("format patch exceeds delivery bound")
	}
	_, err = os.Stdout.Write(data)
	return err
}
