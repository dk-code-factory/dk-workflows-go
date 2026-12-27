package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSelectedSourcesAliasesPreserveFileResourcesAndMissingRoots(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "actual/sub"), 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "actual/sub/a.go")
	if err := os.WriteFile(file, []byte("source"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("actual", filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	selected, err := CaptureSelectedSources(context.Background(), root, []string{"alias/sub", "alias/absent"}, []string{"alias", "actual/sub/a.go"})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := Resource(file)
	if err != nil {
		t.Fatal(err)
	}
	if !value.Equal(legacy, selected.Resources["alias/sub/a.go"]) || selected.Routes["alias/sub/a.go"] != "actual/sub/a.go" || !value.Equal(selected.Resources["alias/absent"], value.Map{"kind": "missing"}) || !value.Equal(selected.Files, []string{"alias/sub/a.go"}) {
		t.Fatal(selected)
	}
	if _, err := CaptureSelectedSources(context.Background(), root, []string{"alias/sub"}, []string{"alias"}); err == nil || !strings.Contains(err.Error(), "not an admitted Git source") {
		t.Fatal("tracked alias admitted an independently ignored target", err)
	}
	if err := os.Symlink("missing", filepath.Join(root, "actual/sub/dangling")); err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureSelectedSources(context.Background(), root, []string{"alias/sub"}, nil); err == nil {
		t.Fatal("descendant traversal failure became a complete capture")
	}
}

func TestSelectedSourcesBoundAmplificationEscapesAndCancellation(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"base", "branch"} {
		if err := os.Mkdir(filepath.Join(root, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "base/file"), []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if err := os.Symlink("../base", filepath.Join(root, "branch", name)); err != nil {
			t.Fatal(err)
		}
	}
	w := selectedSources{ctx: context.Background(), root: root, capturer: NewContinuationResourceCapturer(context.Background()), capture: true, selection: SelectedSources{Resources: value.Map{}, Routes: value.Map{}}}
	w.capturer.remaining = 4
	if err := w.visit("branch", map[string]bool{}); err == nil || !strings.Contains(err.Error(), "traversal limit") {
		t.Fatal("alias traversal replenished the shared node budget", err)
	}
	if err := os.Symlink(".", filepath.Join(root, "base/cycle")); err != nil {
		t.Fatal(err)
	}
	if _, err := SelectSourcePaths(context.Background(), root, []string{"base"}); err == nil || !strings.Contains(err.Error(), "cyclic") {
		t.Fatal(err)
	}
	for _, destination := range []string{t.TempDir(), filepath.Join(root, ".git")} {
		if err := os.MkdirAll(destination, 0700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "escape")
		if err := os.Symlink(destination, link); err != nil {
			t.Fatal(err)
		}
		if _, err := SelectSourcePaths(context.Background(), root, []string{"escape"}); err == nil {
			t.Fatal("logical selection escaped the source tree", destination)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := SelectSourcePaths(ctx, root, []string{"branch"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestSelectedSourceOverlapAtTraversalLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := selectedSources{ctx: ctx, root: t.TempDir(), capturer: NewContinuationResourceCapturer(ctx), selection: SelectedSources{Resources: value.Map{}, Routes: value.Map{}}}
	w.capturer.remaining = 1
	for range 2 {
		if err := w.visit("missing", nil); err != nil {
			t.Fatal(err)
		}
	}
	if w.capturer.remaining != 0 || len(w.selection.Missing) != 1 {
		t.Fatal(w.selection, w.capturer.remaining)
	}
	if err := w.visit("other", nil); err == nil || !strings.Contains(err.Error(), "traversal limit") {
		t.Fatal("new path visited after exhaustion", err)
	}
}
