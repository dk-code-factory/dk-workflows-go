package tasks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestResourceRejectsAcyclicSymlinkAmplification(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for n := 0; n < 12; n++ {
		dir := filepath.Join(root, fmt.Sprint(n))
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			if err := os.WriteFile(filepath.Join(dir, "leaf"), []byte("content"), 0600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		for _, name := range []string{"a", "b"} {
			if err := os.Symlink(filepath.Join(root, fmt.Sprint(n-1)), filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	remaining := 100
	if _, err := resource(context.Background(), filepath.Join(root, "11"), map[string]bool{}, &remaining); err == nil || !strings.Contains(err.Error(), "traversal limit") {
		t.Fatal(err)
	}
}
func TestResourceRejectsInvalidUTF8AndHonorsCancellation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{string([]byte{'x', 0xfe}), string([]byte{'x', 0xff})} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0600); err != nil {
			t.Skip(err)
		}
	}
	if _, err := Resource(root); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ResourceContext(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
func TestResourcePreservesAdmittedFingerprint(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("content"), 0755); err != nil {
		t.Fatal(err)
	}
	got, err := Resource(root)
	if err != nil {
		t.Fatal(err)
	}
	want := value.Map{"kind": "directory", "link": nil, "children": value.Map{"file": value.Map{"kind": "file", "sha256": value.Hash([]byte("content")), "executable": true, "link": nil}}}
	if !value.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestResourceCapturerSharesBudgetAndRejectsDepth(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "leaf")
	if err := os.WriteFile(path, []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	capturer := NewResourceCapturer(context.Background())
	capturer.remaining = 2
	for n := 0; n < 2; n++ {
		if _, err := capturer.Capture(path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := capturer.Capture(path); err == nil {
		t.Fatal("capture reset its traversal budget")
	}
	ancestors := map[string]bool{}
	for n := 0; n < resourceDepthLimit; n++ {
		ancestors[fmt.Sprint(n)] = true
	}
	remaining := resourceNodeLimit
	if _, err := resource(context.Background(), path, ancestors, &remaining); err == nil {
		t.Fatal("depth limit ignored")
	}
}
