package config

import (
	"errors"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// workflowChanges keeps untouched private values out of the proposal and
// journal. Presence is distinct from an explicit null, including resets.
func workflowChanges(old, next value.Map, prefix []any) []any {
	keys := make([]string, 0, len(old)+len(next))
	for k := range old {
		keys = append(keys, k)
	}
	for k := range next {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	changes := []any{}
	for _, k := range slices.Compact(keys) {
		left, had := old[k]
		right, has := next[k]
		if had == has && value.Equal(left, right) {
			continue
		}
		path := append(slices.Clone(prefix), k)
		if value.Obj(left) != nil && value.Obj(right) != nil {
			changes = append(changes, workflowChanges(value.Obj(left), value.Obj(right), path)...)
			continue
		}
		item := value.Map{"path": path}
		if had {
			item["before"] = left
		}
		if has {
			item["after"] = right
		}
		changes = append(changes, item)
	}
	return changes
}

func expandWorkflow(op value.Map, raw []byte) (value.Map, error) {
	if len(op) != 4 || op["domain"] != "workflow" || op["action"] != "set" || value.List(op["changes"]) == nil {
		return nil, errors.New("invalid retained workflow changes")
	}
	original := value.Map{}
	if raw != nil {
		var err error
		original, err = value.Object(raw)
		if err != nil {
			return nil, err
		}
	}
	result := value.Clone(original).(value.Map)
	for _, item := range value.List(op["changes"]) {
		change := value.Obj(item)
		path := value.List(change["path"])
		if len(path) == 0 {
			return nil, errors.New("empty workflow settings path")
		}
		parent := result
		for _, part := range path[:len(path)-1] {
			parent = value.Obj(parent[value.String(part)])
			if parent == nil {
				return nil, errors.New("workflow settings parent changed")
			}
		}
		key := value.String(path[len(path)-1])
		if v, ok := change["after"]; ok {
			parent[key] = v
		} else {
			delete(parent, key)
		}
	}
	if !value.Equal(workflowChanges(original, result, nil), op["changes"]) {
		return nil, errors.New("workflow change set does not match original settings")
	}
	return value.Map{"domain": "workflow", "scope": op["scope"], "action": "set", "value": result}, nil
}
