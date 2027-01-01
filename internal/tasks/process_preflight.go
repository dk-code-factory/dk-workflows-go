package tasks

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func ProcessCalls(settings value.Map, process string) ([]any, error) {
	processes := value.Obj(settings["processes"])
	if processes == nil || process != "" && processes[process] == nil {
		return nil, errors.New("unknown workflow process")
	}
	calls := []any{}
	active := map[string]bool{}
	var visit func(any, string) error
	visit = func(raw any, location string) error {
		call, err := config.ProcessCall(raw, value.Obj(settings["skill_defaults"]))
		if err != nil {
			return fmt.Errorf("%s: %w", location, err)
		}
		signature := value.MustDigest(call)
		if active[signature] {
			return fmt.Errorf("recursive reviewer at %s", location)
		}
		active[signature] = true
		defer delete(active, signature)
		calls = append(calls, value.Map{"location": location, "invocation": call})
		if reviewers, ok := value.Obj(call["options"])["reviewers"]; ok {
			flat, err := flatCalls(reviewers)
			if err != nil {
				return err
			}
			for i, child := range flat {
				if err := visit(child, fmt.Sprintf("%s/options/reviewers/%d", location, i)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(processes)) {
		if process != "" && name != process {
			continue
		}
		row := value.Obj(processes[name])
		prefix := "/processes/" + name
		if err := visit(row["coordinator"], prefix+"/coordinator"); err != nil {
			return nil, err
		}
		assignments := value.Obj(row["tasks"])
		for _, key := range slices.Sorted(maps.Keys(assignments)) {
			if err := visit(assignments[key], prefix+"/tasks/"+key); err != nil {
				return nil, err
			}
		}
		for n, raw := range value.List(row["finalizers"]) {
			group, err := flatCalls([]any{raw})
			if err != nil {
				return nil, err
			}
			for i, child := range group {
				if err := visit(child, fmt.Sprintf("%s/finalizers/%d/%d", prefix, n, i)); err != nil {
					return nil, err
				}
			}
		}
		for _, phase := range []string{"before_cycle", "after_cycle"} {
			for i, hook := range value.List(value.Obj(row["hooks"])[phase]) {
				if err := visit(hook, fmt.Sprintf("%s/hooks/%s/%d", prefix, phase, i)); err != nil {
					return nil, err
				}
			}
		}
	}
	return calls, nil
}
