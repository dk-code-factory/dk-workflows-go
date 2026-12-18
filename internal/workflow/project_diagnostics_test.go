package workflow

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Cargo diagnostics emit only the process group started by this fixture.
// They read bounded process stat records to determine group membership, then
// emit details only for matching members. They read no environment, argv or
// source and establish no tool identity, permission, freshness or success.
func cargoExecutionDiagnostics(t *testing.T, parent context.Context) (context.Context, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	started := time.Now()
	process := make(chan int, 1)
	observed := func(phase string, pid int) {
		remaining := time.Duration(0)
		if deadline, ok := ctx.Deadline(); ok {
			remaining = time.Until(deadline)
		}
		t.Logf("cargo_process phase=%s elapsed=%s deadline_remaining=%s pid=%d", phase, time.Since(started), remaining, pid)
		if phase == "started" {
			select {
			case process <- pid:
			default:
			}
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var pid int
		select {
		case pid = <-process:
		case <-ctx.Done():
			return
		}
		// Two bounded observations distinguish preflight delay from a blocked or
		// CPU-active compiler/linker, within the caller's execution bound.
		for _, delay := range []time.Duration{2 * time.Second, 8 * time.Second} {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if runtime.GOOS == "linux" {
				t.Logf("cargo_owned_group elapsed=%s pid=%d state=%s", time.Since(started), pid, cargoOwnedProcessState(ctx, pid))
			}
		}
	}()
	var once sync.Once
	join := func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(join)
	return context.WithValue(ctx, projectProcessObservationKey{}, observed), join
}

func cargoOwnedProcessState(ctx context.Context, group int) string {
	directory, err := os.Open("/proc")
	if err != nil {
		return "unavailable"
	}
	defer directory.Close()
	records := []string{}
	scanned := 0
	for {
		entries, err := directory.ReadDir(256)
		if err != nil && err != io.EOF {
			return "unavailable"
		}
		for _, entry := range entries {
			scanned++
			if scanned > 4096 {
				return fmt.Sprintf("scan-bound reached owned=%v", records)
			}
			if ctx.Err() != nil {
				return "canceled"
			}
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid <= 0 {
				continue
			}
			raw, err := cargoDiagnosticRead(filepath.Join("/proc", entry.Name(), "stat"), 8192)
			if err != nil || len(raw) > 8192 {
				continue
			}
			text := string(raw)
			open, close := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
			if open < 0 || close <= open {
				continue
			}
			fields := strings.Fields(text[close+1:])
			if len(fields) < 13 {
				continue
			}
			pgrp, err := strconv.Atoi(fields[2])
			if err != nil || pgrp != group {
				continue
			}
			name := text[open+1 : close]
			if len(name) > 64 {
				name = name[:64]
			}
			wait := "unavailable"
			if raw, err := cargoDiagnosticRead(filepath.Join("/proc", entry.Name(), "wchan"), 128); err == nil && len(raw) <= 128 {
				wait = strings.TrimSpace(string(raw))
			}
			executable := "unavailable"
			if path, err := os.Readlink(filepath.Join("/proc", entry.Name(), "exe")); err == nil && len(path) <= 4096 {
				executable = filepath.Base(path)
			}
			records = append(records, fmt.Sprintf("{pid:%d name:%q executable:%q state:%s parent:%s user_ticks:%s system_ticks:%s wait:%q threads:%s}", pid, name, executable, fields[0], fields[1], fields[11], fields[12], wait, cargoOwnedThreadState(ctx, pid)))
			if len(records) == 32 {
				return fmt.Sprintf("process-bound reached owned=%v", records)
			}
		}
		if err == io.EOF {
			break
		}
	}
	return fmt.Sprint(records)
}

// The process-group check above precedes this owned task-directory read. Thread
// records distinguish an idle proxy from a compiler whose workers are active.
// These diagnostics are observations only, with no authority or success role.
func cargoOwnedThreadState(ctx context.Context, pid int) string {
	directory, err := os.Open(filepath.Join("/proc", strconv.Itoa(pid), "task"))
	if err != nil {
		return "unavailable"
	}
	defer directory.Close()
	entries, err := directory.ReadDir(16)
	if err != nil && err != io.EOF {
		return "unavailable"
	}
	records := []string{}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return "canceled"
		}
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		root := filepath.Join("/proc", strconv.Itoa(pid), "task", entry.Name())
		raw, err := cargoDiagnosticRead(filepath.Join(root, "stat"), 8192)
		if err != nil {
			continue
		}
		close := strings.LastIndexByte(string(raw), ')')
		if close < 0 {
			continue
		}
		fields := strings.Fields(string(raw)[close+1:])
		if len(fields) < 13 {
			continue
		}
		wait := "unavailable"
		if raw, err := cargoDiagnosticRead(filepath.Join(root, "wchan"), 128); err == nil {
			wait = strings.TrimSpace(string(raw))
		}
		records = append(records, fmt.Sprintf("{tid:%s state:%s user_ticks:%s system_ticks:%s wait:%q}", entry.Name(), fields[0], fields[11], fields[12], wait))
	}
	return fmt.Sprintf("bounded16:%v", records)
}

func cargoDiagnosticRead(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("diagnostic read bound")
	}
	return raw, nil
}

func TestProjectExecutionDiagnosticsOwnedScopeAndCancellation(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("Linux process-group observation")
	}
	directory := nativeProjectToolFixture(t, `package main
import "time"
func main() { for { time.Sleep(time.Second) } }
`, "diagnostic-fixture")
	command := exec.Command(filepath.Join(directory, "diagnostic-fixture"))
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	joined := make(chan error, 1)
	started := false
	// Independent fixture teardown remains registered before Start/assertions.
	t.Cleanup(func() {
		if !started {
			return
		}
		_ = command.Process.Kill()
		select {
		case <-joined:
		case <-time.After(2 * time.Second):
			t.Error("diagnostic fixture did not join")
		}
	})
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	started = true
	go func() { joined <- command.Wait() }()
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx, join := cargoExecutionDiagnostics(t, parent)
	defer join()
	observeProjectProcess(ctx, "started", command.Process.Pid)
	state := cargoOwnedProcessState(ctx, command.Process.Pid)
	if !strings.Contains(state, fmt.Sprintf("{pid:%d ", command.Process.Pid)) {
		t.Fatalf("missing owned process: %s", state)
	}
	if !strings.Contains(state, "executable:\"diagnostic-fixture\"") || !strings.Contains(state, fmt.Sprintf("{tid:%d ", command.Process.Pid)) {
		t.Fatalf("missing owned executable/thread observation: %s", state)
	}
	if strings.Contains(state, fmt.Sprintf("{pid:%d ", os.Getpid())) {
		t.Fatal("observation included foreign process group")
	}
	cancel()
	join()
	join() // Cleanup/repeated joins must retain the same completed observer.
	select {
	case err := <-joined:
		started = false
		t.Fatalf("diagnostics controlled native process: %v", err)
	default:
	}
	if state := cargoOwnedProcessState(ctx, command.Process.Pid); state != "canceled" {
		t.Fatalf("canceled observation: %s", state)
	}
}
