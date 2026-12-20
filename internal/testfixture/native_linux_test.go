package testfixture

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/testprocess"
)

func TestNativeExecutableWriteExcludesForks(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	// Other parallel tests may hold ForkLock too. Select only this test in an
	// isolated child so that an unrelated fork cannot conceal a missing guard.
	if testprocess.Run(t, func(ctx context.Context, args, environment []string) ([]byte, error) {
		command := exec.CommandContext(ctx, os.Args[0], args...)
		command.Env = environment
		return command.CombinedOutput()
	}) {
		return
	}
	path := filepath.Join(t.TempDir(), "fixture")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	fifo, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer fifo.Close()
	connection, err := fifo.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var capacity uintptr
	var errno syscall.Errno
	if err := connection.Control(func(fd uintptr) {
		capacity, _, errno = syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETPIPE_SZ, 0)
	}); err != nil {
		t.Fatal(err)
	}
	if errno != 0 || capacity == 0 {
		t.Fatal("pipe capacity", capacity, errno)
	}
	if err := fifo.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- writeNativeExecutable(path, make([]byte, int(capacity)+2)) }()
	joined := false
	defer func() {
		// Removing the last reader also releases a writer after any read error.
		_ = fifo.Close()
		if !joined {
			select {
			case err := <-done:
				t.Log("writer cleanup:", err)
			case <-time.After(5 * time.Second):
				t.Error("fixture writer did not stop after closing its reader")
			}
		}
	}()
	// Observing one byte proves the writer is open. Capacity+1 bytes remain,
	// so it cannot finish writing or close until this reader drains more.
	if _, err := io.ReadFull(fifo, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if syscall.ForkLock.TryLock() {
		syscall.ForkLock.Unlock()
		t.Error("fork can inherit the live executable writer")
	}
	if _, err := io.CopyN(io.Discard, fifo, int64(capacity)+1); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		joined = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fixture writer did not finish after draining its reader")
	}
	if !syscall.ForkLock.TryLock() {
		t.Fatal("successful write retained the fork guard")
	}
	syscall.ForkLock.Unlock()
	if err := writeNativeExecutable(filepath.Join(t.TempDir(), "missing", "fixture"), nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("write error was not preserved", err)
	}
	if !syscall.ForkLock.TryLock() {
		t.Fatal("failed write retained the fork guard")
	}
	syscall.ForkLock.Unlock()
}
