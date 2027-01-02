package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/service"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestServiceClients(t *testing.T) {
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
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	dir := developmentCheckout(t, root)
	loc := storage.Locations{Home: filepath.Join(root, "home")}
	source := servicepolicy.Source{Path: filepath.Join(root, "operator.json")}
	if err := os.WriteFile(source.Path, []byte(`{"version":1,"repositories":{"o/r":{"profile":"observe"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "run", "q")
	queue, err := scheduler.Open(ctx, loc, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer queue.Close()
	var calls atomic.Int32
	active, stopped := make(chan struct{}), make(chan struct{})
	server := service.Server{Locations: loc, Queue: queue, Policy: source, Runner: func(ctx context.Context, id string, input plugin.Input) (value.Map, error) {
		calls.Add(1)
		if input.Request == "waiting" {
			settle, err := servicepolicy.BeginProvider(ctx, "codex")
			if err != nil {
				t.Error(err)
				return nil, err
			}
			close(active)
			<-ctx.Done()
			if err = settle(false); err != nil {
				t.Error(err)
			}
			close(stopped)
			return nil, ctx.Err()
		}
		if input.Request != "review" || servicepolicy.Local(ctx, "apply") == nil {
			t.Error("lost admission")
		}
		return value.Map{"complete": true}, nil
	}}
	cli := func(action string, args ...string) value.Map {
		t.Helper()
		var out bytes.Buffer
		if err := command(ctx, append([]string{"service", action, "--socket", path}, args...), &out, io.Discard, loc); err != nil {
			t.Fatal(action, err)
		}
		m, err := value.Object(out.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	start := func() func() {
		run, cancel := context.WithCancel(ctx)
		result := make(chan error, 1)
		go func() { result <- server.Serve(run, path) }()
		if cli("health", "--wait", "5s")["healthy"] != true {
			t.Fatal("health")
		}
		return func() {
			cancel()
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		}
	}
	shutdown := start()
	defer func() { shutdown() }()
	if err := server.Serve(ctx, path); err == nil {
		t.Fatal("second dispatcher admitted")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	cli("pause")
	cli("onboard", "--repository", "github.com/o/r", "--directory", dir)
	payload := value.Map{"repository": "github.com/o/r", "key": "client-1", "workflow": value.Map{"directory": dir, "skill": "dk-workflows:dk-code-simplify", "request": "review"}}
	file := filepath.Join(root, "job.json")
	if err := storage.Write(file, payload); err != nil {
		t.Fatal(err)
	}
	submitted := cli("submit", "--input", file)
	id := value.String(value.Obj(submitted["job"])["id"])
	if id == "" {
		t.Fatal(submitted)
	}
	shutdown()
	shutdown = start()
	if value.Obj(cli("status")["status"])["mode"] != "paused" {
		t.Fatal("pause lost")
	}
	input, write := io.Pipe()
	read, output := io.Pipe()
	result := make(chan error, 1)
	go func() {
		result <- serviceCommand(ctx, []string{"service", "mcp", "--socket", path}, input, output, io.Discard, loc)
	}()
	defer write.Close()
	defer read.Close()
	encode, decode := json.NewEncoder(write), json.NewDecoder(read)
	decode.UseNumber()
	rpc := func(id int, method string, args value.Map) value.Map {
		t.Helper()
		request := value.Map{"jsonrpc": "2.0", "method": method, "params": args}
		if id != 0 {
			request["id"] = id
		}
		if err := encode.Encode(request); err != nil {
			t.Fatal(err)
		}
		if id == 0 {
			return nil
		}
		var reply value.Map
		if err := decode.Decode(&reply); err != nil || reply["error"] != nil {
			t.Fatal(reply, err)
		}
		return value.Obj(reply["result"])
	}
	rpc(1, "initialize", value.Map{"protocolVersion": "2025-06-18"})
	rpc(0, "notifications/initialized", value.Map{})
	tool := func(id int, action string, args value.Map) value.Map {
		t.Helper()
		result := rpc(id, "tools/call", value.Map{"name": "service_" + action, "arguments": args})
		if result["isError"] != false {
			t.Fatal(result)
		}
		return value.Obj(result["structuredContent"])
	}
	if got := tool(2, "submit", payload); !value.Equal(got, submitted) {
		t.Fatal("replay", got, submitted)
	}
	if got := tool(3, "queue", value.Map{}); !value.Equal(got, cli("queue")) {
		t.Fatal("queue", got)
	}
	if got := tool(4, "queue", value.Map{"all": true}); !value.Equal(got, cli("queue", "--all")) || !value.Text(got["digest"]) || len(value.List(got["jobs"])) != 1 {
		t.Fatal("queue snapshot", got)
	}
	if got := tool(5, "report", value.Map{}); !value.Equal(got, cli("report")) || value.Int(value.Obj(value.Obj(got["report"])["total"])["jobs_queued"]) != 1 {
		t.Fatal("report", got)
	}
	if calls.Load() != 0 {
		t.Fatal("paused dispatch")
	}
	if value.Obj(cli("drain")["status"])["drained"] != true {
		t.Fatal("drain")
	}
	payload["key"] = "new"
	if _, err := service.Call(ctx, path, "submit", payload); err == nil {
		t.Fatal("drain admitted new work")
	}
	if value.Obj(tool(6, "maintenance", value.Map{})["status"])["stop"] != "maintenance" {
		t.Fatal("maintenance")
	}
	if value.Obj(cli("emergency")["status"])["stop"] != "emergency" {
		t.Fatal("emergency")
	}
	if value.Obj(tool(7, "reset-stop", value.Map{})["status"])["mode"] != "paused" {
		t.Fatal("reset")
	}
	tool(4, "resume", value.Map{})
	for {
		status := value.Obj(cli("status", "--id", id)["job"])
		if status["state"] == "succeeded" {
			if !value.Text(status["workflow"]) || calls.Load() != 1 {
				t.Fatal(status, calls.Load())
			}
			break
		}
		if status["state"] != "queued" && status["state"] != "running" {
			t.Fatal(status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	value.Obj(payload["workflow"])["request"] = "waiting"
	tool(8, "submit", payload)
	select {
	case <-active:
	case <-ctx.Done():
		t.Fatal("workflow never started")
	}
	cli("emergency")
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("active provider not canceled")
	}
	write.Close()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
