package tasks

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const reviewerRunner = "dk-workflows:dk-pr-reviewers-run"

type taskPlan struct {
	configuration  config.Effective
	settings       value.Map
	parent         value.Map
	simplification bool
}

func composeReviewers(loader config.Loader, repo, upstream string, settings, policy value.Map) (value.Map, error) {
	if policy["enabled"] != true {
		return settings, nil
	}
	extra, err := loader.SimplificationCall(policy, repo, upstream)
	if err != nil {
		return nil, err
	}
	composed := value.Clone(settings).(value.Map)
	composed["reviewers"] = append(value.List(composed["reviewers"]), extra)
	return composed, nil
}

// Resolve the parent every time an assignment is prepared or recaptured.
// Scheduling and other reviewers are deliberately excluded from parent.
func resolveTaskPlan(loader config.Loader, repo, upstream, skill, kind string, options value.Map, workflow any) (taskPlan, error) {
	if workflow == nil {
		resolved, err := loader.Effective(skill, repo, upstream, options)
		return taskPlan{settings: resolved.Options, configuration: resolved}, err
	}
	selector := value.Obj(workflow)
	owner := value.String(selector["skill"])
	if skill != reviewerRunner || kind != "reviewers" || len(options) != 0 || owner != reviewOwner && owner != fixOwner {
		return taskPlan{}, errors.New("workflow-bound reviewers require the live review or fix runner")
	}
	for name := range selector {
		if name != "skill" && name != "index" && name != "options" {
			return taskPlan{}, errors.New("unknown reviewer workflow field")
		}
	}
	if selector["options"] != nil && value.Obj(selector["options"]) == nil {
		return taskPlan{}, errors.New("invalid reviewer workflow options")
	}
	parent, err := loader.Effective(owner, repo, upstream, value.Obj(selector["options"]))
	if err != nil {
		return taskPlan{}, err
	}
	raw, err := selectedOccurrence(parent.Options["tasks"], selector["index"])
	if err != nil {
		return taskPlan{}, err
	}
	call, err := loader.TaskCall(raw, repo, upstream)
	if err != nil {
		return taskPlan{}, err
	}
	if call["skill"] != reviewerRunner {
		return taskPlan{}, errors.New("workflow task no longer selects the reviewer runner")
	}
	opts := value.Obj(call["options"])
	runner, err := loader.Effective(reviewerRunner, repo, upstream, opts)
	if err != nil {
		return taskPlan{}, err
	}
	behavior, err := loader.Behavior(reviewerRunner, "default", repo, upstream, value.Obj(call["behavior"]), opts)
	if err != nil {
		return taskPlan{}, err
	}
	assignment := value.Clone(call).(value.Map)
	delete(assignment, "options")
	delete(assignment, "behavior")
	mergeTask := value.Map{"assigned_instructions": behavior.Prompt}
	mergeTaskInstructions(mergeTask, call)
	assignment["instructions"] = mergeTask["assigned_instructions"]
	policy := value.Obj(parent.Options["simplification"])
	settings, err := composeReviewers(loader, repo, upstream, runner.Options, policy)
	if err != nil {
		return taskPlan{}, err
	}
	settings = value.Merge(settings, value.Map{})
	for _, k := range []string{"limits", "permissions"} {
		settings[k] = parent.Options[k]
	}
	return taskPlan{settings: settings, configuration: runner, parent: assignment, simplification: policy["enabled"] == true}, nil
}

func composedRunner(owner, kind, skill string) bool {
	return (owner == reviewOwner || owner == fixOwner) && kind == "tasks" && skill == reviewerRunner
}

// SkillPlan preserves grouping and occurrence-local options. Applying the
// inherited call options again would mislabel their original source.
func SkillPlan(loader config.Loader, repo, upstream, skill, kind string, opts value.Map, workflow any, resolved bool) (value.Map, error) {
	if kind != "tasks" && kind != "finalizers" && kind != "reviewers" {
		return nil, errors.New("expected tasks, finalizers or reviewers")
	}
	selection, err := resolveTaskPlan(loader, repo, upstream, config.CanonicalSkill(skill), kind, opts, workflow)
	if err != nil {
		return nil, err
	}
	result := value.Obj(value.Clone(selection.configuration))
	if selection.parent != nil {
		result["workflow_assignment"] = selection.parent
		result["workflow_limits"] = selection.settings["limits"]
		result["workflow_permissions"] = selection.settings["permissions"]
		value.Obj(result["options"])["reviewers"] = selection.settings["reviewers"]
	}
	raw, ok := selection.settings[kind]
	if !ok {
		raw = []any{}
	}
	groups, err := config.Groups(raw)
	if err != nil {
		return nil, err
	}
	calls, err := flatCalls(raw)
	if err != nil {
		return nil, err
	}
	original, expanded := []any{}, []any{}
	index := 0
	for _, group := range groups {
		original = append(original, calls[index:index+len(group)])
		entries := []any{}
		for _, local := range group {
			if resolved {
				call, err := loader.TaskCall(calls[index], repo, upstream)
				if err != nil {
					return nil, err
				}
				entry := value.Map{"index": index, "invocation": call, "configuration": nil}
				if local.Skill != "" {
					settings, err := loader.Effective(local.Skill, repo, upstream, local.Options)
					if err != nil {
						return nil, err
					}
					entry["configuration"] = value.Clone(settings)
				}
				entries = append(entries, entry)
			}
			index++
		}
		expanded = append(expanded, entries)
	}
	result["groups"] = original
	if resolved {
		result["resolved_groups"] = expanded
	}
	return result, nil
}
