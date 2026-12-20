// Package testfixture supplies cached native executables for offline tests.
package testfixture

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

//go:embed testdata/nativefixture/main.go
var nativeSource []byte

// Runner keeps process construction in the calling test. It runs Go with the
// supplied arguments and environment and returns its combined output.
type Runner func(context.Context, []string, []string) ([]byte, error)

var buildFlags = []string{"build", "-trimpath", "-ldflags=-s -w"}

// Native installs an independent executable and its configuration in a private
// test directory. Only compiled bytes are cached; configuration, files, process
// state and test results are never shared. Call before replacing Go on PATH.
func Native(t *testing.T, name string, config map[string]string, run Runner) string {
	t.Helper()
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if deadline, ok := t.Deadline(); ok {
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, deadline)
		defer stop()
	}
	environment := buildEnvironment()
	output, err := run(ctx, []string{"env", "-json", "GOCACHE", "GOVERSION", "GOROOT", "GOTOOLDIR", "GOOS", "GOARCH", "GOAMD64", "GOARM64", "GOEXPERIMENT", "CGO_ENABLED"}, environment)
	if err != nil {
		t.Fatalf("native fixture toolchain: %v: %s", err, output)
	}
	var toolchain map[string]string
	if err := json.Unmarshal(output, &toolchain); err != nil {
		t.Fatalf("native fixture toolchain metadata: %v", err)
	}
	cache := toolchain["GOCACHE"]
	if cache == "off" {
		cache = t.TempDir()
		environment = append(environment, "GOCACHE="+cache)
	}
	if !filepath.IsAbs(cache) || toolchain["GOVERSION"] == "" || toolchain["GOTOOLDIR"] == "" {
		t.Fatal("native fixture needs an absolute Go cache and identified toolchain")
	}
	delete(toolchain, "GOCACHE")
	key := cacheKey(nativeSource, toolchain)
	root := filepath.Join(cache, "dk-workflows-native-fixtures", "v1")
	binary, hit, err := cachedBinary(ctx, root, key, environment, run)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	if filepath.Base(name) != name || name == "." || name == "" {
		t.Fatal("native fixture needs a plain executable name")
	}
	path := filepath.Join(directory, name)
	if err := writeNativeExecutable(path, binary); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".json", data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Logf("native_fixture_cache_hit=%t preparation=%s executable_bytes=%d", hit, time.Since(started), len(binary))
	return directory
}

func writeNativeExecutable(path string, binary []byte) error {
	// O_CLOEXEC closes at exec, so a concurrent fork could retain this writer
	// after we close it and make the fixture fail with ETXTBSY. Exclude forks
	// through close; see https://go.dev/issue/22315.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(path, binary, 0700)
}

func buildEnvironment() []string {
	// Preserve the caller's cache locations, but make these standard-library-only
	// helpers independent of module/workspace settings, cgo and target overrides.
	return append(os.Environ(), "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GO111MODULE=off", "CGO_ENABLED=0", "GOEXPERIMENT=", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "GOAMD64=v1", "GOARM64=v8.0", "GOPROXY=off", "GOSUMDB=off")
}

func cacheKey(source []byte, toolchain map[string]string) string {
	data, _ := json.Marshal(struct {
		Source    []byte
		Toolchain map[string]string
		Flags     []string
	}{source, toolchain, buildFlags})
	return digest(data)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readBinary(directory string) ([]byte, bool) {
	binary, err := os.ReadFile(filepath.Join(directory, "fixture"))
	if err != nil || len(binary) == 0 {
		return nil, false
	}
	hash, err := os.ReadFile(filepath.Join(directory, "sha256"))
	return binary, err == nil && string(hash) == digest(binary)
}

func cachedBinary(ctx context.Context, root, key string, environment []string, run Runner) ([]byte, bool, error) {
	directory := filepath.Join(root, key)
	if binary, ok := readBinary(directory); ok {
		return binary, true, nil
	}
	// The existing OS lock also coordinates separate package/test processes and
	// is released by the OS on interruption. No stale lock-directory recovery.
	unlock, err := storage.Lock(ctx, filepath.Join(root, key+".lock"))
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	if binary, ok := readBinary(directory); ok {
		return binary, true, nil
	}
	build, err := os.MkdirTemp(root, ".build-")
	if err != nil {
		return nil, false, err
	}
	defer os.RemoveAll(build)
	source := filepath.Join(build, "main.go")
	if err := os.WriteFile(source, nativeSource, 0600); err != nil {
		return nil, false, err
	}
	args := append(append([]string{}, buildFlags...), "-o", filepath.Join(build, "fixture"), source)
	if output, err := run(ctx, args, environment); err != nil {
		return nil, false, fmt.Errorf("native fixture compilation: %w: %s", err, output)
	}
	binary, err := os.ReadFile(filepath.Join(build, "fixture"))
	if err != nil || len(binary) == 0 {
		return nil, false, fmt.Errorf("native fixture compiler produced no executable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(build, "sha256"), []byte(digest(binary)), 0600); err != nil {
		return nil, false, err
	}
	// Publish only complete entries, and replace damaged entries under the lock.
	if err := os.RemoveAll(directory); err != nil {
		return nil, false, err
	}
	if err := os.Rename(build, directory); err != nil {
		return nil, false, err
	}
	return binary, false, nil
}
