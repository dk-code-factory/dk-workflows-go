package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/jsonunicode"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

type tool struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	InputSchema value.Map `json:"inputSchema"`
}

func tools() []tool {
	str := func() value.Map { return value.Map{"type": "string"} }
	object := func(properties value.Map, required ...string) value.Map {
		schema := value.Map{"type": "object", "properties": properties, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	id := func() value.Map { return value.Map{"type": "string", "pattern": "^[a-f0-9]{32}$"} }
	result := []tool{
		{"inspect_setup", "Read live setup guidance, scoped settings availability, validation recipes, prerequisites and integration gaps without writing or starting work.", object(value.Map{"directory": str(), "repository": str(), "upstream": str()}, "directory")},
		{"start_workflow", "Start one Go-owned workflow. Go resolves existing configuration, routes and stages; unsupported controllers fail without host fallback. Preserve the original request. Accepted work outlives this tool call; never repeat start to poll or recover an uncertain response.", object(value.Map{"skill": str(), "request": value.Map{"type": "string", "maxLength": 1048576}, "directory": str(), "pr": str(), "options": value.Map{"type": "object"}, "validation": config.ValidationSchema(), "decision_policies": policies.Schema(), "integrations": config.IntegrationRequirementSchema(), "agent": value.Map{"type": "object"}, "inputs": value.Map{"type": "object"}, "reuse_contract": value.Map{"type": "string", "maxLength": 4096}, "managed_workspace": value.Map{"type": "boolean"}, "development": DevelopmentSchema()}, "skill", "request", "directory")},
		{"link_development_pr", "Associate an actual live PR with the same development request, only under its original local-link authorization. Never creates a PR or changes task identities.", object(value.Map{"id": id(), "pr": str(), "repository": str()}, "id", "pr")},
		{"answer_workflow", "Record the exact original user statement as an immutable sourced clarification or permit=true answer for its exact retained question. Returns private decision reports; does not resume or authorize retry/recovery.", object(value.Map{"id": id(), "question": str(), "governing": str(), "statement": str(), "interpretation": str(), "permit": value.Map{"type": "boolean"}}, "id", "question", "governing", "statement", "interpretation")},
		{"workflow_status", "Read a retained run, stable private decision reports and its terminal result. Interrupted work is never replayed.", object(value.Map{"id": id()}, "id")},
		{"wait_workflow", "Wait up to 20 seconds for the same Go-owned run. A wait cancellation cancels only waiting. Repeat waiting on the same id while queued or running.", object(value.Map{"id": id(), "wait_seconds": value.Map{"type": "integer", "minimum": 0, "maximum": 20}}, "id")},
		{"resume_workflow", "Continue the same retained request and budgets. Completed work is preserved; interrupted native work requires its matching recovery claim; a failed task without an active claim requires explicit retry.", object(value.Map{"id": id(), "retry": value.Map{"type": "boolean"}, "recover": str()}, "id")},
		{"cancel_workflow", "Cancel a run owned by this plugin server, preserving accepted native receipts and results.", object(value.Map{"id": id()}, "id")},
		{"list_workflows", "Inspect a bounded page of retained runs after an uncertain response. Optional admission_key filters before pagination; use next_before as before to recover older keyed or unkeyed requests. Does not start or resume work.", object(value.Map{"directory": str(), "admission_key": value.Map{"type": "string", "maxLength": 128}, "before": id()})},
	}
	for _, name := range decisions.ToolNames {
		result = append(result, tool{name, "Read private repository commitments or typed evidence, applicability and proof handles. Pages are capped at 8 KB. Knowledge grants no authority or permission. Search never starts bootstrap or changes scope.", decisions.ToolSchema(name)})
	}
	return result
}

// Serve implements the bounded newline-delimited MCP stdio transport. The read
// loop remains available while tools wait or native workflows execute. Stdout
// contains JSON-RPC only. EOF and parent cancellation cooperatively close jobs.
func Serve(parent context.Context, input io.Reader, output io.Writer, manager *Manager) (serveErr error) {
	return serveTools(parent, input, output, manager, tools(), dispatch)
}

func serveTools(parent context.Context, input io.Reader, output io.Writer, manager *Manager, catalog []tool, call func(context.Context, *Manager, string, json.RawMessage) (value.Map, error)) (serveErr error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	// A disconnected host may stop reading while a response fills its pipe.
	// Closing owned stdio on cancellation also releases blocked response writers.
	stopOutputClose := context.AfterFunc(ctx, func() {
		if c, ok := output.(io.Closer); ok {
			_ = c.Close()
		}
	})
	defer stopOutputClose()
	defer func() {
		grace, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if manager != nil {
			serveErr = errors.Join(serveErr, manager.Close(grace))
		}
	}()
	var writeMu sync.Mutex
	var transportErr error
	write := func(v any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		if transportErr != nil {
			return
		}
		if err := json.NewEncoder(output).Encode(v); err != nil {
			transportErr = err
			cancel()
		}
	}
	fail := func(id json.RawMessage, code int, message string) {
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		write(value.Map{"jsonrpc": "2.0", "id": id, "error": value.Map{"code": code, "message": message}})
	}
	succeed := func(id json.RawMessage, result any) { write(value.Map{"jsonrpc": "2.0", "id": id, "result": result}) }
	schemas := map[string]*jsonschema.Schema{}
	for _, t := range catalog {
		raw, _ := json.Marshal(t.InputSchema)
		var schema any
		_ = json.Unmarshal(raw, &schema)
		compiler := jsonschema.NewCompiler()
		if err := compiler.AddResource("tool.json", schema); err != nil {
			return err
		}
		compiled, err := compiler.Compile("tool.json")
		if err != nil {
			return err
		}
		schemas[t.Name] = compiled
	}
	// A reader goroutine lets a signal end an idle stdio server. Closing the
	// caller-owned reader unblocks its scan on shutdown when supported.
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 4096), 2<<20)
		for scanner.Scan() {
			line := bytes.Clone(scanner.Bytes())
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
		readErr <- scanner.Err()
		close(lines)
	}()
	defer func() {
		if c, ok := input.(io.Closer); ok {
			_ = c.Close()
		}
	}()
	var callsMu sync.Mutex
	calls := map[string]context.CancelFunc{}
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	initialized, ready := false, false
	for {
		var line []byte
		var open bool
		select {
		case <-ctx.Done():
			writeMu.Lock()
			err := transportErr
			writeMu.Unlock()
			if err != nil {
				return err
			}
			return nil
		case line, open = <-lines:
			if !open {
				if err := <-readErr; err != nil {
					return errors.New("invalid or oversized MCP stdio frame")
				}
				return nil
			}
		}
		var message struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if !json.Valid(line) {
			fail(nil, -32700, "invalid JSON-RPC frame")
			continue
		}
		if json.Unmarshal(line, &message) != nil {
			fail(nil, -32600, "invalid JSON-RPC request")
			continue
		}
		if message.JSONRPC != "2.0" || message.Method == "" {
			fail(message.ID, -32600, "invalid JSON-RPC request")
			continue
		}
		if len(message.ID) == 0 || bytes.Equal(message.ID, []byte("null")) {
			switch message.Method {
			case "notifications/initialized":
				ready = initialized
			case "notifications/cancelled":
				var p struct {
					ID json.RawMessage `json:"requestId"`
				}
				if json.Unmarshal(message.Params, &p) == nil {
					callsMu.Lock()
					if stop := calls[idKey(p.ID)]; stop != nil {
						stop()
					}
					callsMu.Unlock()
				}
			}
			continue
		}
		var idValue any
		decoder := json.NewDecoder(bytes.NewReader(message.ID))
		decoder.UseNumber()
		_ = decoder.Decode(&idValue)
		switch idValue.(type) {
		case string, json.Number:
		default:
			fail(nil, -32600, "request id must be string or number")
			continue
		}
		switch message.Method {
		case "initialize":
			if initialized {
				fail(message.ID, -32600, "already initialized")
				continue
			}
			var p struct {
				Version string `json:"protocolVersion"`
			}
			if json.Unmarshal(message.Params, &p) != nil || p.Version == "" {
				fail(message.ID, -32602, "protocolVersion required")
				continue
			}
			version := p.Version
			switch version {
			case "2024-11-05", "2025-03-26", "2025-06-18":
			default:
				version = "2025-06-18"
			}
			initialized = true
			succeed(message.ID, value.Map{"protocolVersion": version, "capabilities": value.Map{"tools": value.Map{}}, "serverInfo": value.Map{"name": "dk-workflows-go", "version": Version}, "instructions": "Skills submit and await workflows. Go owns all routing, stages, state and native workers. Do not implement missing controllers in the host."})
		case "ping":
			succeed(message.ID, value.Map{})
		case "tools/list":
			if !ready {
				fail(message.ID, -32002, "initialize the MCP session first")
				continue
			}
			succeed(message.ID, value.Map{"tools": catalog})
		case "tools/call":
			if !ready {
				fail(message.ID, -32002, "initialize the MCP session first")
				continue
			}
			var p struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if json.Unmarshal(message.Params, &p) != nil || schemas[p.Name] == nil {
				fail(message.ID, -32602, "unknown tool or invalid call parameters")
				continue
			}
			if len(p.Arguments) == 0 {
				p.Arguments = json.RawMessage(`{}`)
			}
			var arguments value.Map
			if json.Unmarshal(p.Arguments, &arguments) != nil || schemas[p.Name].Validate(arguments) != nil {
				fail(message.ID, -32602, "invalid tool arguments; use the advertised input schema")
				continue
			}
			callsMu.Lock()
			if len(calls) >= 32 || calls[idKey(message.ID)] != nil {
				callsMu.Unlock()
				fail(message.ID, -32600, "too many in-flight calls or duplicate request id")
				continue
			}
			callCtx, stop := context.WithCancel(ctx)
			calls[idKey(message.ID)] = stop
			callsMu.Unlock()
			workers.Add(1)
			go func(id json.RawMessage, name string, args json.RawMessage, callCtx context.Context, stop context.CancelFunc) {
				defer workers.Done()
				defer stop()
				defer func() { callsMu.Lock(); delete(calls, idKey(id)); callsMu.Unlock() }()
				result, err := call(callCtx, manager, name, args)
				text := ""
				if err != nil {
					text = err.Error()
				} else {
					raw, e := json.Marshal(result)
					if e != nil {
						err = e
						text = "could not encode workflow result"
					} else {
						text = string(raw)
					}
				}
				response := value.Map{"content": []any{value.Map{"type": "text", "text": text}}, "isError": err != nil}
				if err == nil {
					response["structuredContent"] = result
				}
				succeed(id, response)
			}(bytes.Clone(message.ID), p.Name, bytes.Clone(p.Arguments), callCtx, stop)
		default:
			fail(message.ID, -32601, "method not supported")
		}
	}
}

func idKey(raw json.RawMessage) string {
	var v any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&v) != nil {
		return ""
	}
	if number, ok := v.(json.Number); ok {
		// Compare numeric values without rounding or expanding the exponent.
		text := string(number)
		sign := ""
		if strings.HasPrefix(text, "-") {
			sign, text = "-", text[1:]
		}
		exponent := new(big.Int)
		if i := strings.IndexAny(text, "eE"); i >= 0 {
			if _, ok := exponent.SetString(text[i+1:], 10); !ok {
				return ""
			}
			text = text[:i]
		}
		whole, fraction, _ := strings.Cut(text, ".")
		digits := strings.TrimLeft(whole+fraction, "0")
		if digits == "" {
			return "0"
		}
		coefficient := strings.TrimRight(digits, "0")
		exponent.Add(exponent, big.NewInt(int64(len(digits)-len(coefficient)-len(fraction))))
		return sign + coefficient + "e" + exponent.String()
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func dispatch(ctx context.Context, m *Manager, name string, args json.RawMessage) (value.Map, error) {
	for _, tool := range decisions.ToolNames {
		if tool == name {
			if m.ReadDecisions != nil {
				return m.ReadDecisions(ctx, name, args)
			}
			return decisions.ReadTool(ctx, m.locations, name, args)
		}
	}
	if name == "link_development_pr" {
		var p struct {
			ID         string `json:"id"`
			PR         string `json:"pr"`
			Repository string `json:"repository"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return nil, err
		}
		return m.LinkDevelopmentPRToRepository(ctx, p.ID, p.PR, p.Repository)
	}
	if name == "answer_workflow" {
		// Params/arguments remain RawMessage through the transport. Validate the
		// original bytes before encoding/json can repair user answer provenance.
		if err := jsonunicode.Validate(args); err != nil {
			return nil, err
		}
		var p struct {
			Permit         bool   `json:"permit"`
			ID             string `json:"id"`
			Question       string `json:"question"`
			Governing      string `json:"governing"`
			Statement      string `json:"statement"`
			Interpretation string `json:"interpretation"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return nil, err
		}
		return m.Answer(ctx, p.ID, policies.Answer{Permit: p.Permit, Question: p.Question, Governing: p.Governing, Statement: p.Statement, Interpretation: p.Interpretation})
	}
	if name == "inspect_setup" {
		var p struct {
			Directory  string `json:"directory"`
			Repository string `json:"repository"`
			Upstream   string `json:"upstream"`
		}
		if err := json.Unmarshal(args, &p); err != nil {
			return nil, err
		}
		repository, upstream, err := github.RepositoryContext(ctx, p.Directory, p.Repository, "", p.Upstream)
		if err != nil {
			return nil, err
		}
		inventory, err := (config.Loader{Locations: m.locations}).InspectSetup(ctx, p.Directory, repository, upstream, nil)
		return value.Map{"setup": inventory}, err
	}
	if name == "start_workflow" {
		var in Input
		decoder := json.NewDecoder(bytes.NewReader(args))
		decoder.UseNumber()
		if decoder.Decode(&in) != nil {
			return nil, errors.New("invalid workflow input")
		}
		return m.Start(ctx, in)
	}
	var p struct {
		Before       string `json:"before"`
		AdmissionKey string `json:"admission_key"`
		Retry        bool   `json:"retry"`
		Recover      string `json:"recover"`
		ID           string `json:"id"`
		Directory    string `json:"directory"`
		Wait         *int   `json:"wait_seconds"`
	}
	if json.Unmarshal(args, &p) != nil {
		return nil, errors.New("invalid workflow input")
	}
	switch name {
	case "resume_workflow":
		return m.Resume(ctx, p.ID, tasks.Continuation{Retry: p.Retry, Recover: p.Recover})
	case "workflow_status":
		return m.StatusContext(ctx, p.ID)
	case "wait_workflow":
		seconds := 20
		if p.Wait != nil {
			seconds = *p.Wait
		}
		return m.Wait(ctx, p.ID, time.Duration(seconds)*time.Second)
	case "cancel_workflow":
		return m.CancelContext(ctx, p.ID)
	case "list_workflows":
		rows, next, err := m.ListPageContext(ctx, p.Directory, p.AdmissionKey, p.Before)
		return value.Map{"runs": rows, "next_before": next}, err
	}
	return nil, errors.New("unknown workflow tool")
}
