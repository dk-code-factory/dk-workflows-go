package tasks

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const reviewerRunner = "dk-workflows:dk-pr-reviewers-run"

type taskPlan struct {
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
		return taskPlan{settings: resolved.Options}, err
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
	return taskPlan{settings: settings, parent: assignment, simplification: policy["enabled"] == true}, nil
}

func composedRunner(owner, kind, skill string) bool {
	return (owner == reviewOwner || owner == fixOwner) && kind == "tasks" && skill == reviewerRunner
}
