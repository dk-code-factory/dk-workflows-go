package service

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPrivateSocketRecovery(t *testing.T) {
	t.Parallel()
	root, err := os.MkdirTemp("", "dk-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	loc := storage.Locations{Home: filepath.Join(root, "home")}
	store, err := scheduler.Open(ctx, loc, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := servicepolicy.Source{Path: filepath.Join(root, "policy")}
	if err := os.WriteFile(policy.Path, []byte(`{"version":1,"repositories":{"o/r":{"profile":"observe"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	s := Server{Locations: loc, Queue: store, Policy: policy, Runner: func(context.Context, string, plugin.Input) (value.Map, error) {
		t.Error("unexpected workflow")
		return nil, nil
	}}
	path := filepath.Join(root, "queue")
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Serve(ctx, path); err == nil {
		t.Fatal("replaced file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	if err := s.Serve(ctx, path); err == nil {
		t.Fatal("public socket directory")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := s.Serve(ctx, path); err == nil || err.Error() != "socket already in use" {
		listener.Close()
		t.Fatalf("expected live socket refusal, got %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	// A concurrent fork can briefly retain the listener after Close.
	// Wait for a genuinely stale socket before starting recovery. Never
	// retry the server itself or accept a missing socket as stale.
	dialer := net.Dialer{}
	for {
		conn, err := dialer.DialContext(ctx, "unix", path)
		if errors.Is(err, syscall.ECONNREFUSED) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	result := make(chan error, 1)
	go func() { result <- s.Serve(ctx, path) }()
	for {
		if _, err := Call(ctx, path, "health", value.Map{}); err == nil {
			break
		}
		select {
		case err := <-result:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err = store.Submit(ctx, scheduler.Spec{Repository: "github.com/o/r", Key: "private-request", Policy: value.Hash(nil), Input: value.Map{"request": "private-text"}}); err != nil {
		t.Fatal(err)
	}
	scrape, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer scrape.Close()
	if _, err = io.WriteString(scrape, "GET /metrics HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(scrape)
	if err != nil || !strings.Contains(string(response), `dk_workflows_jobs{repository="github.com/o/r"} 1`) || strings.Contains(string(response), "private-") {
		t.Fatal(string(response), err)
	}
	slow, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown hung on incomplete frame")
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("stale socket", err)
	}
}
