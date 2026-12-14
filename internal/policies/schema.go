package policies

import "github.com/dk-code-factory/dk-workflows-go/internal/value"

// Schema rejects ignored permission/confidence fields at the transport boundary.
func Schema() value.Map {
	str := func() value.Map { return value.Map{"type": "string", "minLength": 1} }
	object := func(props value.Map, required ...string) value.Map {
		schema := value.Map{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	array := func(items value.Map) value.Map { return value.Map{"type": "array", "items": items} }
	selector := object(value.Map{"kind": value.Map{"enum": []string{"file", "directory", "glob"}}, "path": str()}, "kind", "path")
	scope := object(value.Map{"tasks": array(str()), "paths": array(selector), "exclusions": array(selector), "modes": array(str()), "change_kinds": array(str()), "semantic": str(), "decision_exceptions": array(str())})
	source := object(value.Map{"kind": value.Map{"enum": []string{"request", "preference", "decision"}}, "id": str(), "quote": str()}, "kind", "quote")
	policy := object(value.Map{"id": str(), "instruction": str(), "source": source, "scope": scope, "interpretation": value.Map{"enum": []string{"structured", "semantic"}}, "evidence": str(), "ambiguity": str(), "stop_workflow": value.Map{"type": "boolean"}}, "id", "instruction", "source", "scope", "interpretation")
	return object(value.Map{"policies": value.Map{"type": "array", "maxItems": 128, "items": policy}}, "policies")
}
