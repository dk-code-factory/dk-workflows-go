package experiment

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestConcurrentPreparationCannotReplaceSnapshot(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "snapshots", "1.json")
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	collecting, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- prepareSnapshot(ctx, path, func() error {
			close(collecting)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return storage.Write(path, value.Map{"fingerprint": "first"})
		})
	}()
	select {
	case <-collecting:
	case err := <-first:
		t.Fatalf("preparation stopped before collection: %v", err)
	case <-ctx.Done():
		t.Fatal("preparation did not enter collection:", ctx.Err())
	}
	waiting, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	called := false
	err := prepareSnapshot(waiting, path, func() error { called = true; return nil })
	close(release)
	select {
	case firstErr := <-first:
		if firstErr != nil {
			t.Fatal(firstErr)
		}
	case <-ctx.Done():
		t.Fatal("preparation did not finish:", ctx.Err())
	}
	if !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatal("concurrent collector entered", called, err)
	}
	if err = prepareSnapshot(ctx, path, func() error {
		return storage.Write(path, value.Map{"fingerprint": "replacement"})
	}); err == nil {
		t.Fatal("existing snapshot replaced")
	}
	snapshot, err := storage.Read(path)
	if err != nil || snapshot["fingerprint"] != "first" {
		t.Fatal(snapshot, err)
	}
}

func TestSnapshotPathsPreserveEmptyDiffAndExactFilenames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := fixture(t, false)
	source := filepath.Join(root, "seed", ".git")
	paths, err := snapshotPaths(ctx, root, source, "HEAD", "HEAD")
	if err != nil || paths == nil || len(paths) != 0 {
		t.Fatal("empty diff must yield an empty array", paths, err)
	}
	name := " spaced\nfilename "
	seed := filepath.Join(root, "seed")
	if err := os.WriteFile(filepath.Join(seed, name), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := git(ctx, seed, "add", "--", name); err != nil {
		t.Fatal(err)
	}
	if _, err := git(ctx, seed, "commit", "-m", "add path"); err != nil {
		t.Fatal(err)
	}
	paths, err = snapshotPaths(ctx, root, source, "HEAD^", "HEAD")
	if err != nil || len(paths) != 1 || paths[0] != name {
		t.Fatal("changed filename lost", paths, err)
	}
}
