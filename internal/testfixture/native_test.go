package testfixture

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestNativeFixtureExecutable(t *testing.T) {
	t.Parallel()
	directory := Native(t, "fixture", map[string]string{"mode": "wait"}, func(ctx context.Context, args, environment []string) ([]byte, error) {
		command := exec.CommandContext(ctx, "go", args...)
		command.Env = environment
		return command.CombinedOutput()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if output, err := exec.CommandContext(ctx, filepath.Join(directory, "fixture"), "exit").CombinedOutput(); err != nil {
		t.Fatalf("cached executable: %v: %s", err, output)
	}
}

func TestNativeFixtureCacheReusesBytesAndIsolatesTests(t *testing.T) {
	t.Parallel()
	cache := t.TempDir()
	var builds atomic.Int32
	run := func(_ context.Context, args, _ []string) ([]byte, error) {
		if args[0] == "env" {
			return json.Marshal(map[string]string{"GOCACHE": cache, "GOVERSION": "fixture-go", "GOTOOLDIR": "fixture-toolchain"})
		}
		builds.Add(1)
		return nil, os.WriteFile(args[len(args)-2], []byte("original executable"), 0700)
	}
	first := Native(t, "go", map[string]string{"mode": "first"}, run)
	// A fixture may rewrite its own executable; its cached original and every
	// other test's independent copy must remain intact.
	if err := os.WriteFile(filepath.Join(first, "go"), []byte("replaced"), 0700); err != nil {
		t.Fatal(err)
	}
	second := Native(t, "cargo", map[string]string{"mode": "second"}, run)
	binary, err := os.ReadFile(filepath.Join(second, "cargo"))
	if err != nil || string(binary) != "original executable" || builds.Load() != 1 {
		t.Fatal("cache was rebuilt or shared writable bytes", string(binary), builds.Load(), err)
	}
	config, err := os.ReadFile(filepath.Join(second, "cargo.json"))
	if err != nil || !bytes.Contains(config, []byte(`"second"`)) {
		t.Fatal("test-specific configuration was reused", string(config), err)
	}
}

func TestNativeFixtureCacheSerializesBuildsAndRepairsDamage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var builds atomic.Int32
	run := func(_ context.Context, args, _ []string) ([]byte, error) {
		builds.Add(1)
		return nil, os.WriteFile(args[len(args)-2], []byte("complete executable"), 0700)
	}
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			binary, _, err := cachedBinary(context.Background(), root, "same", nil, run)
			if err != nil || string(binary) != "complete executable" {
				t.Errorf("concurrent cache reader: %q: %v", binary, err)
			}
		}()
	}
	group.Wait()
	if builds.Load() != 1 {
		t.Fatal("concurrent users compiled more than once", builds.Load())
	}
	if err := os.WriteFile(filepath.Join(root, "same", "fixture"), []byte("damaged"), 0700); err != nil {
		t.Fatal(err)
	}
	binary, hit, err := cachedBinary(context.Background(), root, "same", nil, run)
	if err != nil || hit || string(binary) != "complete executable" || builds.Load() != 2 {
		t.Fatal("damaged executable was reused", hit, builds.Load(), err)
	}
}

func TestNativeFixtureCacheDoesNotPublishFailedBuild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	failure := errors.New("compiler interrupted")
	_, _, err := cachedBinary(context.Background(), root, "failed", nil, func(_ context.Context, args, _ []string) ([]byte, error) {
		if err := os.WriteFile(args[len(args)-2], []byte("partial executable"), 0700); err != nil {
			return nil, err
		}
		return nil, failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if _, ok := readBinary(filepath.Join(root, "failed")); ok {
		t.Fatal("failed compilation was cached")
	}
	if entries, err := filepath.Glob(filepath.Join(root, ".build-*")); err != nil || len(entries) != 0 {
		t.Fatal("interrupted build directory retained", entries, err)
	}
}

func TestNativeFixtureCacheKeyTracksSourceAndToolchain(t *testing.T) {
	t.Parallel()
	original := cacheKey([]byte("source"), map[string]string{"GOVERSION": "one", "GOARCH": "amd64"})
	for _, changed := range []string{
		cacheKey([]byte("changed source"), map[string]string{"GOVERSION": "one", "GOARCH": "amd64"}),
		cacheKey([]byte("source"), map[string]string{"GOVERSION": "two", "GOARCH": "amd64"}),
		cacheKey([]byte("source"), map[string]string{"GOVERSION": "one", "GOARCH": "arm64"}),
	} {
		if changed == original {
			t.Fatal("changed inputs reused the original binary")
		}
	}
}
