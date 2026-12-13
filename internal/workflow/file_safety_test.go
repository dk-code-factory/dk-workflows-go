package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// These helpers finish their writes synchronously. Keep race instrumentation and
// caller options, but avoid the race runtime's one-second exit sleep per child.
func fileSafetyHelperEnv() []string {
	return append(os.Environ(), "GORACE="+os.Getenv("GORACE")+" atexit_sleep_ms=0")
}

func TestWritesRejectUnboundedAndNonregularTargets(t *testing.T) {
	if root := os.Getenv("DK_UNSAFE_WRITE_TEST_ROOT"); root != "" {
		tools, err := RepositoryTools(root, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range tools {
			if tool.Name == "write_file" {
				raw, _ := json.Marshal(value.Map{"path": os.Getenv("DK_UNSAFE_WRITE_TEST_PATH"), "content": "replacement", "expected_sha256": os.Getenv("DK_UNSAFE_WRITE_TEST_HASH")})
				if _, err := tool.Execute(context.Background(), raw); err == nil {
					t.Fatal("unsafe target accepted")
				}
				return
			}
		}
		t.Fatal("write tool missing")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	for _, name := range []string{"device", "dangling"} {
		target := "/dev/zero"
		if name == "dangling" {
			target = filepath.Join(root, "missing")
		}
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	large, err := os.Create(filepath.Join(root, "large"))
	if err != nil {
		t.Fatal(err)
	}
	if err = large.Truncate((8 << 20) + 1); err != nil {
		t.Fatal(err)
	}
	large.Close()
	for _, name := range []string{"device", "dangling", "pipe", "large"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			expected := ""
			if name == "large" {
				expected = value.Hash(make([]byte, (8<<20)+1))
			}
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWritesRejectUnboundedAndNonregularTargets$")
			command.WaitDelay = time.Second
			command.Env = append(fileSafetyHelperEnv(), "DK_UNSAFE_WRITE_TEST_ROOT="+root, "DK_UNSAFE_WRITE_TEST_PATH="+name, "DK_UNSAFE_WRITE_TEST_HASH="+expected)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("bounded rejection: %v %s", err, output)
			}
		})
	}
}

func TestRepositoryWritesSerializeAcrossProcesses(t *testing.T) {
	// The helper changes the process environment; keep this parent sequential.
	if root := os.Getenv("DK_EDIT_TEST_ROOT"); root != "" {
		tools, err := RepositoryTools(root, true)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(os.Getenv("DK_EDIT_TEST_READY"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		blocked := os.Getenv("DK_EDIT_TEST_BLOCKED") != ""
		if blocked {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
		}
		for _, tool := range tools {
			if tool.Name == "write_file" {
				path := os.Getenv("DK_EDIT_TEST_PATH")
				if path == "" {
					path = "source"
				}
				raw, _ := json.Marshal(value.Map{"path": path, "content": "updated", "expected_sha256": value.Hash([]byte("original"))})
				_, err := tool.Execute(ctx, raw)
				if blocked {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("writer bypassed held lock: %v", err)
					}
					fmt.Println("WRITE_BLOCKED")
					return
				}
				if err == nil {
					fmt.Println("WRITE_OK")
				} else if strings.Contains(err.Error(), "source changed since read") {
					fmt.Println("WRITE_STALE")
				} else {
					t.Fatal(err)
				}
			}
		}
		return
	}
	for _, mode := range []string{"aliases", "overlapping-roots", "case-aliases", "unicode-aliases", "parent-case-aliases"} {
		t.Run(mode, func(t *testing.T) { testRepositoryWritesSerializeAcrossProcesses(t, mode) })
	}
}

func testRepositoryWritesSerializeAcrossProcesses(t *testing.T, mode string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(root, checkout); err != nil {
		t.Fatal(err)
	}
	roots := []string{root, checkout}
	paths := []string{"source", "source"}
	if mode == "overlapping-roots" {
		roots[0] = checkout
		roots[1] = filepath.Join(checkout, "nested")
		paths[0] = filepath.Join("nested", "source")
	}
	switch mode {
	case "case-aliases":
		paths[1] = "SOURCE"
	case "unicode-aliases":
		paths = []string{"\u00e9", "e\u0301"}
	case "parent-case-aliases":
		paths = []string{filepath.Join("nested", "source"), filepath.Join("NESTED", "SOURCE")}
	}
	target := filepath.Join(root, paths[0])
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if mode == "case-aliases" || mode == "unicode-aliases" || mode == "parent-case-aliases" {
		original, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		alias, err := os.Stat(filepath.Join(roots[1], paths[1]))
		if errors.Is(err, os.ErrNotExist) {
			t.Skip("filesystem does not provide this filename alias")
		}
		if err != nil || !os.SameFile(original, alias) {
			t.Fatalf("alias identity: %v", err)
		}
	}
	lock, err := repositoryEditLock(target)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := storage.Lock(ctx, lock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	blockedContext, cancelBlocked := context.WithTimeout(ctx, 10*time.Second)
	defer cancelBlocked()
	blocked := exec.CommandContext(blockedContext, os.Args[0], "-test.run=^TestRepositoryWritesSerializeAcrossProcesses$")
	blocked.WaitDelay = time.Second
	blocked.Env = append(fileSafetyHelperEnv(), "DK_EDIT_TEST_ROOT="+roots[1], "DK_EDIT_TEST_PATH="+paths[1], "DK_EDIT_TEST_READY="+filepath.Join(root, "blocked-ready"), "DK_EDIT_TEST_BLOCKED=1")
	if output, err := blocked.CombinedOutput(); err != nil || !strings.Contains(string(output), "WRITE_BLOCKED") {
		t.Fatalf("held lock: %v %s", err, output)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "original" {
		t.Fatalf("blocked writer changed source: %q %v", data, err)
	}
	commands := make([]*exec.Cmd, 2)
	outputs := make([]bytes.Buffer, 2)
	waited := make([]bool, 2)
	t.Cleanup(func() {
		for n, command := range commands {
			if command != nil && command.Process != nil && !waited[n] {
				_ = command.Process.Kill()
				_ = command.Wait()
			}
		}
	})
	for n := range commands {
		commands[n] = exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRepositoryWritesSerializeAcrossProcesses$")
		commands[n].WaitDelay = time.Second
		commands[n].Env = append(fileSafetyHelperEnv(), "DK_EDIT_TEST_ROOT="+roots[n], "DK_EDIT_TEST_PATH="+paths[n], "DK_EDIT_TEST_READY="+filepath.Join(root, fmt.Sprintf("ready%d", n)))
		commands[n].Stdout = &outputs[n]
		commands[n].Stderr = &outputs[n]
		if err = commands[n].Start(); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for n := range commands {
		for {
			if _, err = os.Stat(filepath.Join(root, fmt.Sprintf("ready%d", n))); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("writer did not become ready")
			}
			time.Sleep(time.Millisecond)
		}
	}
	unlock()
	unlock = nil
	accepted, stale := 0, 0
	for n, command := range commands {
		err = command.Wait()
		waited[n] = true
		if err != nil {
			t.Fatalf("%v: %s", err, &outputs[n])
		}
		if strings.Contains(outputs[n].String(), "WRITE_OK") {
			accepted++
		}
		if strings.Contains(outputs[n].String(), "WRITE_STALE") {
			stale++
		}
	}
	if accepted != 1 || stale != 1 {
		t.Fatalf("accepted=%d stale=%d outputs=%v", accepted, stale, outputs)
	}
}

func TestEditLockUsesParentIdentityAcrossNamesAndReplacement(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "source")
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	lock, err := repositoryEditLock(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(root, "SOURCE"), filepath.Join(alias, "source"), filepath.Join(alias, "e\u0301")} {
		got, err := repositoryEditLock(path)
		if err != nil || got != lock {
			t.Fatalf("parent lock differs for %q: %q != %q: %v", path, got, lock, err)
		}
	}
	replacement := filepath.Join(root, "replacement")
	if err := os.WriteFile(replacement, []byte("updated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, target); err != nil {
		t.Fatal(err)
	}
	got, err := repositoryEditLock(target)
	if err != nil || got != lock {
		t.Fatalf("replacement changed lock: %q != %q: %v", got, lock, err)
	}
}

func TestRepositoryWriteCreatesNestedParentsWithinRoot(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	tools, err := RepositoryTools(root, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, tool := range tools {
		if tool.Name != "write_file" {
			continue
		}
		raw, _ := json.Marshal(value.Map{"path": "nested/deeper/source", "content": "new", "expected_sha256": ""})
		if _, err := tool.Execute(ctx, raw); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(root, "nested", "deeper", "source"))
		if err != nil || string(got) != "new" {
			t.Fatalf("nested write: %q %v", got, err)
		}
		raw, _ = json.Marshal(value.Map{"path": "escape/nested/source", "content": "escaped", "expected_sha256": ""})
		if _, err := tool.Execute(ctx, raw); err == nil {
			t.Fatal("parent symlink escape accepted")
		}
		if _, err := os.Stat(filepath.Join(outside, "nested")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("outside parent created: %v", err)
		}
		return
	}
	t.Fatal("write tool missing")
}

func TestManagedCaptureRejectsInvalidUTF8Filename(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "git", "-C", root, "init")
	command.WaitDelay = time.Second
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", output, err)
	}
	if err := os.WriteFile(filepath.Join(root, string([]byte{'x', 0xff})), []byte("content"), 0600); err != nil {
		t.Skip(err)
	}
	definition := LeafDefinition{Directory: root, ReadOnly: true}
	_, err := definition.Spec(ctx, Request{ID: "read", Role: "verifier", Invocation: config.Invocation{Instructions: "Inspect source", Options: value.Map{}}})
	if err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatal(err)
	}
}
