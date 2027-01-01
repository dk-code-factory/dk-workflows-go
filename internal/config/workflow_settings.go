package config

import (
	"errors"
	"fmt"
	"os"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// WorkflowSettings inspects the legacy process view. Sparse output contains
// only saved keys. The expanded view shares defaults with task admission.
func (l Loader) WorkflowSettings(repo, upstream string, expanded bool) (value.Map, error) {
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repo, "")...)
	if err != nil {
		return nil, err
	}
	defer release()
	result := value.Map{}
	if expanded {
		processes := value.Map{}
		for _, name := range []string{"pr-iter", "pr-fix", "pr-review", "commit-message", "issue", "pr-reviewers-run"} {
			process, err := defaultTaskProcess(name)
			if err != nil {
				return nil, err
			}
			if name == "pr-fix" || name == "pr-review" {
				process["hooks"] = value.Map{"before_cycle": []any{}, "after_cycle": []any{}}
			}
			if name == "pr-iter" {
				process["routes"] = value.Map{"own_pr": "pr-fix", "other_pr": "pr-review"}
			}
			processes[name] = process
		}
		result = value.Map{"schema_version": 1, "accounts": value.Map{"personal": []any{}}, "skill_defaults": value.Map{}, "processes": processes, "extensions": value.Map{}}
	}
	sources := []any{}
	scopes := []string{""}
	if upstream != "" && upstream != repo {
		scopes = append(scopes, upstream)
	}
	if repo != "" {
		scopes = append(scopes, repo)
	}
	for _, scope := range scopes {
		raw, path, err := l.readScope(scope)
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return nil, err
			}
		}
		delete(raw, "$schema")
		sources = append(sources, path)
		previous := value.Obj(result["skill_defaults"])
		result = value.Merge(result, raw)
		for skill, call := range value.Obj(raw["skill_defaults"]) {
			value.Obj(result["skill_defaults"])[skill] = mergeTaskCall(value.Obj(previous[skill]), value.Obj(call))
		}
	}
	if expanded {
		processes := value.Obj(result["processes"])
		for _, name := range []string{"pr-fix", "pr-review", "pr-iter"} {
			owner, err := l.Effective("dk-workflows:dk-"+name, repo, upstream, nil)
			if err != nil {
				return nil, err
			}
			if name == "pr-iter" {
				value.Obj(result["accounts"])["personal"] = owner.Options["personal_accounts"]
				continue
			}
			for _, field := range []string{"permissions", "limits", "finalizers"} {
				if field != "finalizers" || name == "pr-fix" {
					value.Obj(processes[name])[field] = owner.Options[field]
				}
			}
		}
		for name, raw := range processes {
			process := value.Obj(raw)
			if process["coordinator"] == nil {
				return nil, fmt.Errorf("missing coordinator for process %s", name)
			}
			for _, route := range value.Obj(process["routes"]) {
				if processes[value.String(route)] == nil {
					return nil, fmt.Errorf("unknown process route from %s", name)
				}
			}
		}
		if err := ValidateSchema("schemas/config.schema.json", result); err != nil {
			return nil, err
		}
	}
	return value.Map{"settings": result, "sources": sources}, nil
}
