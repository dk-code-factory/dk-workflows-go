package plugin

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type protocolClient struct {
	mu      sync.Mutex
	in      *io.PipeWriter
	replies chan value.Map
	done    chan error
}

type observedOutput struct {
	io.WriteCloser
	started chan struct{}
	once    sync.Once
}

func (o *observedOutput) Write(b []byte) (int, error) {
	o.once.Do(func() { close(o.started) })
	return o.WriteCloser.Write(b)
}

func TestMCPCancellationUnblocksHostThatStoppedReading(t *testing.T) {
	m := testManager(t, func(context.Context, string, Input) (value.Map, error) {
		t.Error("initialization must not start work")
		return nil, nil
	})
	reader, writer := io.Pipe()
	defer reader.Close()
	output := &observedOutput{WriteCloser: writer, started: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n"), output, m)
	}()
	select {
	case <-output.started:
	case <-time.After(15 * time.Second):
		t.Fatal("server did not start its response")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("server blocked on a host that stopped reading")
	}
}

func clientFixture(t *testing.T, m *Manager) *protocolClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &protocolClient{in: inW, replies: make(chan value.Map, 32), done: make(chan error, 1)}
	go func() { err := Serve(context.Background(), inR, outW, m); _ = outW.Close(); c.done <- err }()
	go func() {
		defer close(c.replies)
		decoder := json.NewDecoder(outR)
		for {
			var v value.Map
			if decoder.Decode(&v) != nil {
				return
			}
			c.replies <- v
		}
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		select {
		case err := <-c.done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(15 * time.Second):
			t.Error("MCP server did not close")
		}
		_ = outR.Close()
	})
	return c
}
func (c *protocolClient) send(t *testing.T, id, method string, params any) {
	t.Helper()
	v := value.Map{"jsonrpc": "2.0", "method": method}
	if id != "" {
		v["id"] = id
	}
	if params != nil {
		v["params"] = params
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := json.NewEncoder(c.in).Encode(v); err != nil {
		t.Fatal(err)
	}
}
func (c *protocolClient) reply(t *testing.T) value.Map {
	t.Helper()
	select {
	case r, ok := <-c.replies:
		if !ok {
			t.Fatal("MCP output closed")
		}
		return r
	case <-time.After(15 * time.Second):
		t.Fatal("MCP response timed out")
	}
	return nil
}
func (c *protocolClient) initialize(t *testing.T) {
	t.Helper()
	c.send(t, "init", "initialize", value.Map{"protocolVersion": "2025-06-18", "capabilities": value.Map{}, "clientInfo": value.Map{"name": "fixture", "version": "1"}})
	r := c.reply(t)
	if value.Obj(r["result"])["protocolVersion"] != "2025-06-18" {
		t.Fatal(r)
	}
	c.send(t, "", "notifications/initialized", nil)
}
func toolParams(name string, args any) value.Map { return value.Map{"name": name, "arguments": args} }
func structured(t *testing.T, r value.Map) value.Map {
	t.Helper()
	result := value.Obj(r["result"])
	if r["error"] != nil || result["isError"] == true {
		t.Fatal(r)
	}
	return value.Obj(result["structuredContent"])
}

func TestMCPInitializationValidationAndConcurrentWaitCancellation(t *testing.T) {
	started := make(chan struct{})
	m := testManager(t, func(ctx context.Context, _ string, in Input) (value.Map, error) {
		if in.Request != "verbatim\n$(do not execute); 'quote'" {
			t.Error("request was reinterpreted")
		}
		close(started)
		<-ctx.Done()
		return value.Map{"complete": false}, ctx.Err()
	})
	c := clientFixture(t, m)
	c.send(t, "before", "tools/list", nil)
	if value.Obj(c.reply(t)["error"])["code"] != float64(-32002) {
		t.Fatal("uninitialized tools admitted")
	}
	c.initialize(t)
	c.send(t, "tools", "tools/list", nil)
	if len(value.List(value.Obj(c.reply(t)["result"])["tools"])) != 8 {
		t.Fatal("wrong tool catalog")
	}
	c.send(t, "bad", "tools/call", toolParams("start_workflow", value.Map{"skill": "unknown", "credential": "must-not-be-echoed"}))
	bad := c.reply(t)
	raw, _ := json.Marshal(bad)
	if bad["error"] == nil || strings.Contains(string(raw), "must-not-be-echoed") {
		t.Fatal(bad)
	}
	in := inputFixture(t)
	in.Request = "verbatim\n$(do not execute); 'quote'"
	c.send(t, "start", "tools/call", toolParams("start_workflow", in))
	id := value.String(structured(t, c.reply(t))["id"])
	<-started
	c.send(t, "waiting", "tools/call", toolParams("wait_workflow", value.Map{"id": id, "wait_seconds": 20}))
	c.send(t, "ping", "ping", nil)
	if r := c.reply(t); r["id"] != "ping" {
		t.Fatal("wait blocked reader", r)
	}
	c.send(t, "", "notifications/cancelled", value.Map{"requestId": "waiting"})
	if r := c.reply(t); r["id"] != "waiting" || value.Obj(r["result"])["isError"] != true {
		t.Fatal(r)
	}
	c.send(t, "status", "tools/call", toolParams("workflow_status", value.Map{"id": id}))
	if state := structured(t, c.reply(t))["state"]; state != "running" {
		t.Fatal("wait cancellation canceled accepted work", state)
	}
	c.send(t, "cancel", "tools/call", toolParams("cancel_workflow", value.Map{"id": id}))
	structured(t, c.reply(t))
	if r := waitTerminal(t, m, id); r["state"] != "canceled" {
		t.Fatal(r)
	}
}

func TestMCPProtocolErrorsAndVersionNegotiation(t *testing.T) {
	m := testManager(t, func(context.Context, string, Input) (value.Map, error) { return value.Map{"complete": true}, nil })
	c := clientFixture(t, m)
	for _, raw := range []string{"{invalid\n", "[]\n"} {
		if _, err := io.WriteString(c.in, raw); err != nil {
			t.Fatal(err)
		}
		if c.reply(t)["error"] == nil {
			t.Fatal("invalid frame admitted")
		}
	}
	c.send(t, "init", "initialize", value.Map{"protocolVersion": "unknown-future"})
	if value.Obj(c.reply(t)["result"])["protocolVersion"] != "2025-06-18" {
		t.Fatal("version not negotiated")
	}
	c.send(t, "", "notifications/initialized", nil)
	c.send(t, "unknown", "unimplemented", nil)
	if value.Obj(c.reply(t)["error"])["code"] != float64(-32601) {
		t.Fatal("unknown method admitted")
	}
	c.send(t, "badwait", "tools/call", toolParams("wait_workflow", value.Map{"id": strings.Repeat("a", 32), "wait_seconds": 21}))
	if c.reply(t)["error"] == nil {
		t.Fatal("unbounded wait admitted")
	}
}

func TestServerEOFCooperativelyCancelsAcceptedNativeWork(t *testing.T) {
	started := make(chan struct{})
	m := testManager(t, func(ctx context.Context, _ string, _ Input) (value.Map, error) {
		close(started)
		<-ctx.Done()
		return value.Map{"complete": false, "receipt": "retained"}, ctx.Err()
	})
	c := clientFixture(t, m)
	c.initialize(t)
	c.send(t, "start", "tools/call", toolParams("start_workflow", inputFixture(t)))
	id := value.String(structured(t, c.reply(t))["id"])
	<-started
	_ = c.in.Close()
	if r := waitTerminal(t, m, id); r["state"] != "canceled" || value.Obj(r["result"])["receipt"] != "retained" {
		t.Fatal(r)
	}
}
