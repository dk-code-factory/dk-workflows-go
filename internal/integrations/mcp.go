package integrations

import (
	"bytes"
	"context"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const mcpVersion = "2025-11-25"

func (b Broker) readMCP(ctx context.Context, r config.IntegrationRequirement, c connection, read reader, endpoint *url.URL, token string) (result, error) {
	if !remoteTool.MatchString(read.Tool) || c.Server == "" || len(c.Server) > 96 ||
		r.Provider == "plugin" && !externalPlugin.MatchString(c.Plugin) || r.Provider == "mcp" && c.Plugin != "" || c.UserEnv != "" {
		return result{}, accessError(r, Unavailable, "registered tool, server or plugin identity is invalid")
	}
	headers := http.Header{
		"Content-Type": []string{"application/json"},
		"Accept":       []string{"application/json, text/event-stream"},
	}
	rpc := func(id int, method string, params value.Map) (value.Map, http.Header, error) {
		payload := value.Map{"jsonrpc": "2.0", "method": method, "params": params}
		if id > 0 {
			payload["id"] = id
		}
		encoded, err := value.Canonical(payload)
		if err != nil || len(encoded) > 4096 {
			return nil, nil, accessError(r, Unavailable, "registered protocol request exceeds its bound")
		}
		raw, received, err := b.exchange(ctx, r, http.MethodPost, endpoint.String(), token, "", headers, bytes.NewReader(encoded), id)
		if err != nil {
			return nil, nil, err
		}
		if id == 0 {
			if len(raw) != 0 {
				return nil, nil, accessError(r, Unavailable, "MCP initialization notification returned unexpected content")
			}
			return nil, received, nil
		}
		projection := mcpResponse(raw, received.Get("Content-Type"), id)
		if projection == nil {
			return nil, nil, accessError(r, Unavailable, "MCP response lacks matching protocol identity")
		}
		if fault := value.Obj(projection["error"]); fault != nil {
			if value.Obj(fault["data"])["disposition"] == "permission-denied" {
				return nil, nil, accessError(r, Denied, "registered server denied source access")
			}
			return nil, nil, accessError(r, Unavailable, "registered server did not establish source access")
		}
		result := value.Obj(projection["result"])
		if result == nil {
			return nil, nil, accessError(r, Unavailable, "MCP response has no structured result")
		}
		return result, received, nil
	}
	init, received, err := rpc(1, "initialize", value.Map{"protocolVersion": mcpVersion, "capabilities": value.Map{}, "clientInfo": value.Map{"name": "dk-workflows-go", "version": "1"}})
	if err != nil {
		return result{}, err
	}
	server := value.Obj(init["serverInfo"])
	capabilities := value.Obj(init["capabilities"])
	if init["protocolVersion"] != mcpVersion || server["name"] != c.Server || !value.Text(server["version"]) || value.Obj(capabilities["tools"]) == nil {
		return result{}, accessError(r, Unavailable, "configured server identity, version or tool capability could not be verified")
	}
	if session := received.Get("Mcp-Session-Id"); session != "" {
		if strings.IndexFunc(session, func(r rune) bool { return r < 0x21 || r > 0x7e || unicode.IsControl(r) }) >= 0 || len(session) > 256 {
			return result{}, accessError(r, Unavailable, "invalid MCP session identity")
		}
		headers.Set("Mcp-Session-Id", session)
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, _, _ = b.exchange(closeCtx, r, http.MethodDelete, endpoint.String(), token, "", headers, nil, 0)
		}()
	}
	headers.Set("MCP-Protocol-Version", mcpVersion)
	if _, _, err = rpc(0, "notifications/initialized", value.Map{}); err != nil {
		return result{}, err
	}
	var declared value.Map
	cursor := ""
	for page := 0; page < 4; page++ {
		params := value.Map{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		discovery, _, err := rpc(2+page, "tools/list", params)
		if err != nil {
			return result{}, err
		}
		tools, ok := discovery["tools"].([]any)
		if !ok || len(tools) > 128 {
			return result{}, accessError(r, Unavailable, "invalid or oversized registered tool inventory")
		}
		for _, raw := range tools {
			tool := value.Obj(raw)
			if tool["name"] != read.Tool {
				continue
			}
			if declared != nil {
				return result{}, accessError(r, Unavailable, "ambiguous registered read tool identity")
			}
			declared = tool
		}
		next := value.String(discovery["nextCursor"])
		if next == "" {
			break
		}
		if len(next) > 256 || next == cursor || page == 3 {
			return result{}, accessError(r, Unavailable, "registered tool inventory exceeds bounded discovery")
		}
		cursor = next
	}
	if declared == nil {
		return result{}, accessError(r, Missing, "registered read tool is absent")
	}
	annotations := value.Obj(declared["annotations"])
	schema := value.Obj(declared["inputSchema"])
	if annotations["readOnlyHint"] != true || schema["type"] != "object" {
		return result{}, accessError(r, Denied, "registered tool does not advertise a structured read-only operation")
	}
	args := read.Arguments
	if args == nil {
		args = value.Map{}
	}
	fetched, _, err := rpc(6, "tools/call", value.Map{"name": read.Tool, "arguments": args})
	if err != nil {
		return result{}, err
	}
	data := value.Obj(fetched["structuredContent"])
	if fetched["isError"] == true && data["disposition"] == "permission-denied" {
		return result{}, accessError(r, Denied, "registered tool denied source access")
	}
	if fetched["isError"] == true || data["scope"] != r.Scope || !value.Text(data["principal"]) || !value.Text(data["revision"]) || !value.Text(data["text"]) {
		return result{}, accessError(r, Unavailable, "registered read failed or returned no scoped evidence")
	}
	body, truncated := sourceText(data["text"], 4096)
	return result{
		identity: value.Map{"endpoint": endpoint.String(), "server": server["name"], "version": server["version"], "plugin": c.Plugin, "tool": read.Tool, "schema": schema, "arguments": args, "principal": data["principal"]},
		source:   value.Map{"scope": r.Scope, "revision": data["revision"], "text": body, "truncated": truncated},
	}, nil
}

func mcpResponse(raw []byte, contentType string, id int) value.Map {
	matching := func(data []byte) value.Map {
		m, err := value.Object(data)
		if err == nil && m["jsonrpc"] == "2.0" && value.Equal(m["id"], id) {
			return m
		}
		return nil
	}
	media, _, _ := mime.ParseMediaType(contentType)
	if media == "application/json" {
		return matching(raw)
	}
	if media == "text/event-stream" {
		var found value.Map
		for _, event := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n\n") {
			var data []string
			for _, line := range strings.Split(event, "\n") {
				if text, ok := strings.CutPrefix(line, "data:"); ok {
					data = append(data, strings.TrimPrefix(text, " "))
				}
			}
			if candidate := matching([]byte(strings.Join(data, "\n"))); candidate != nil {
				if found != nil {
					return nil
				}
				found = candidate
			}
		}
		return found
	}
	return nil
}
