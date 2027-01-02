package plugin

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/jsonunicode"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ServeService exposes only the private daemon transport. It cannot fall back
// to local execution if the service is stopped or refuses a request.
func ServeService(ctx context.Context, input io.Reader, out io.Writer, invoke func(context.Context, string, value.Map) (value.Map, error)) error {
	var catalog []tool
	for _, action := range []string{"status", "health", "report", "capabilities", "improvements", "discover", "queue", "maintenance", "emergency", "reset-stop", "pause", "resume", "drain", "onboard", "submit", "coordinate", "release"} {
		fields := value.Map{}
		required := []string{}
		switch action {
		case "status":
			fields["id"] = value.Map{"type": "string"}
		case "queue":
			fields["all"] = value.Map{"type": "boolean"}
			fields["after"] = value.Map{"type": "integer", "minimum": 0}
		case "release":
			fields["pull"] = value.Map{"type": "integer", "minimum": 1}
			for _, field := range []string{"repository", "action", "version", "notes", "changelog", "compatibility", "approval", "source", "method"} {
				fields[field] = value.Map{"type": "string"}
			}
			required = []string{"repository", "action"}
		case "improvements":
			fields["repository"] = value.Map{"type": "string"}
			required = []string{"repository"}
		case "onboard":
			fields["repository"] = value.Map{"type": "string"}
			fields["directory"] = value.Map{"type": "string"}
			required = []string{"repository", "directory"}
		case "submit", "coordinate":
			for _, t := range tools() {
				if t.Name == "start_workflow" {
					fields["workflow"] = t.InputSchema
				}
			}
			fields["key"] = value.Map{"type": "string"}
			fields["repository"] = value.Map{"type": "string"}
			fields["priority"] = value.Map{"type": "integer", "minimum": 0, "maximum": 9}
			fields["depends"] = value.Map{"type": "array", "items": value.Map{"type": "string"}}
			required = []string{"key", "repository", "workflow"}
			if action == "coordinate" {
				delete(fields, "depends")
				delete(fields, "key")
				fields["after"] = value.Map{"type": "array", "items": value.Map{"type": "string"}}
				fields["require_merge"] = value.Map{"type": "boolean"}
				fields = value.Map{"key": value.Map{"type": "string"}, "children": value.Map{"type": "array", "minItems": 2, "maxItems": 64, "items": value.Map{"type": "object", "required": []string{"repository", "workflow"}, "properties": fields, "additionalProperties": false}}}
				required = []string{"key", "children"}
			}
		}
		schema := value.Map{"type": "object", "properties": fields, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		catalog = append(catalog, tool{"service_" + action, "Private workflow service " + action + ". Reuse the same submission key when recovering a lost response.", schema})
	}
	return serveTools(ctx, input, out, nil, catalog, func(call context.Context, _ *Manager, name string, args json.RawMessage) (value.Map, error) {
		if err := jsonunicode.Validate(args); err != nil {
			return nil, err
		}
		m, err := value.Object(args)
		if err != nil {
			return nil, err
		}
		return invoke(call, strings.TrimPrefix(name, "service_"), m)
	})
}
