package tasks

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// InspectSpec resolves a fresh assignment without starting a task or reserving a cycle.
func (s *Store) InspectSpec(ctx context.Context, item value.Map) (value.Map, error) {
	switch taskKind(item) {
	case "task", "skill", "invocation":
	case "hook":
		if !value.Text(item["cycle"]) {
			return nil, errors.New("hook cycle required")
		}
	case "finalizer":
		if (item["index"] == nil) == (item["finalizer"] == nil) {
			return nil, errors.New("select either a finalizer index or a unique skill")
		}
	default:
		return nil, errors.New("unsupported inspection kind")
	}
	item = value.Clone(item).(value.Map)
	d := value.Obj(item["definition"])
	if d == nil {
		return nil, errors.New("task definition required")
	}
	for _, key := range []string{"inputs", "instructions", "options", "resources"} {
		if _, ok := d[key]; !ok {
			d[key] = value.Map{}
		}
	}
	for _, key := range []string{"invocation_contract", "invocation_schema", "configuration_contract", "configuration_schema"} {
		if _, ok := value.Obj(d["resources"])[key]; ok && (item["kind"] == "invocation" || item["kind"] == "finalizer" || item["kind"] == "hook") {
			return nil, errors.New("reserved invocation resource label")
		}
	}
	spec, err := s.taskDefinition(ctx, item, false)
	if err != nil {
		return nil, err
	}
	if _, err = CaptureSpec(ctx, spec); err != nil {
		return nil, err
	}
	return spec, nil
}

func FinalizerPlan(loader config.Loader, repo, upstream, process string) (value.Map, error) {
	loaded, err := loader.WorkflowSettings(repo, upstream, true)
	if err != nil {
		return nil, err
	}
	row := value.Obj(value.Obj(value.Obj(loaded["settings"])["processes"])[process])
	if row == nil {
		return nil, errors.New("unknown process")
	}
	groups := []any{}
	if plan, ok := row["finalizers"]; ok {
		if _, err = config.Groups(plan); err != nil {
			return nil, err
		}
		for _, raw := range value.List(plan) {
			group, err := flatCalls([]any{raw})
			if err != nil {
				return nil, err
			}
			groups = append(groups, group)
		}
	}
	return value.Map{"groups": groups, "sources": loaded["sources"]}, nil
}
