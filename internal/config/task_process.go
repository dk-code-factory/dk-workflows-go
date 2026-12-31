package config

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// TaskProcess resolves the original named process API. Legacy records carry
// explicit scope paths. Newer records name the upstream and use live scopes.
func (l Loader) TaskProcess(selection value.Map, repository string) (value.Map, value.Map, error) {
	for _, key := range []string{"sources", "process", "kind", "task", "index", "phase"} {
		if _, ok := selection[key]; !ok {
			return nil, nil, errors.New("incomplete process selection")
		}
	}
	upstream, live := selection["upstream"]
	if live && len(selection) != 7 || !live && len(selection) != 6 || upstream != nil && !value.Text(upstream) || !value.Text(selection["process"]) || value.List(selection["sources"]) == nil {
		return nil, nil, errors.New("invalid process selection")
	}
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repository, "")...)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	name := value.String(selection["process"])
	process, err := defaultTaskProcess(name)
	if err != nil {
		return nil, nil, err
	}
	defaults := value.Map{}
	apply := func(raw value.Map) {
		process = value.Merge(process, value.Obj(value.Obj(raw["processes"])[name]))
		for skill, settings := range value.Obj(raw["skill_defaults"]) {
			defaults[skill] = mergeTaskCall(value.Obj(defaults[skill]), value.Obj(settings))
		}
	}
	for _, raw := range value.List(selection["sources"]) {
		path := value.String(raw)
		if !filepath.IsAbs(path) {
			return nil, nil, errors.New("absolute process configuration source required")
		}
		if live {
			continue
		}
		layer, err := storage.Read(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		layer, err = normalizeConfiguration(layer)
		if err != nil {
			return nil, nil, err
		}
		if err = ValidateSchema("schemas/config.schema.json", layer); err != nil {
			return nil, nil, err
		}
		apply(layer)
	}
	if live {
		scopes := []string{""}
		if upstream != nil {
			scopes = append(scopes, value.String(upstream))
		}
		for _, scope := range append(scopes, repository) {
			layer, _, err := l.readScope(scope)
			if err != nil {
				return nil, nil, err
			}
			apply(layer)
		}
		if name == "pr-fix" || name == "pr-review" {
			owner, err := l.Effective("dk-workflows:dk-"+name, repository, value.String(upstream), nil)
			if err != nil {
				return nil, nil, err
			}
			for _, key := range []string{"limits", "permissions", "finalizers"} {
				if v, ok := owner.Options[key]; ok && (key != "finalizers" || name == "pr-fix") {
					process[key] = v
				}
			}
		}
	}
	if process["coordinator"] == nil {
		return nil, nil, errors.New("unknown task process")
	}
	return process, defaults, nil
}

func defaultTaskProcess(name string) (value.Map, error) {
	switch name {
	case "pr-iter", "issue", "commit-message", "pr-reviewers-run":
		return value.Map{"coordinator": "dk-workflows:dk-" + name}, nil
	case "pr-review", "pr-fix":
	default:
		return value.Map{}, nil
	}
	options, err := Defaults("dk-workflows:dk-" + name)
	if err != nil {
		return nil, err
	}
	tasks := value.Map{}
	process := value.Map{"coordinator": "dk-workflows:dk-" + name, "limits": options["limits"], "permissions": options["permissions"], "tasks": tasks}
	if name == "pr-fix" {
		process["finalizers"] = options["finalizers"]
		for purpose, skill := range map[string]string{
			"read_feedback": "pr-feedback-read", "collect_decisions": "pr-decisions", "address_feedback": "pr-feedback-address", "split_scope": "pr-split", "review_changes": "pr-reviewers-run", "organize_commits": "commit-split", "draft_commit_message": "commit-message", "update_description": "pr-description", "reply_to_feedback": "pr-feedback-reply", "check_ci": "ci", "classify_ci_failures": "ci-flakes", "publish_pr_actions": "pr-publish",
		} {
			tasks[purpose] = value.Map{"skill": "dk-workflows:dk-" + skill, "options": value.Map{}, "required": true}
		}
	} else {
		for field, names := range map[string][]string{"tasks": {"read_feedback", "review_changes", "verify_findings", "post_review"}, "finalizers": {"approve_fork_ci", "check_ci", "publish_pr_actions"}} {
			calls := value.List(options[field])
			if len(calls) != len(names) {
				return nil, errors.New("unexpected bundled review process plan")
			}
			for index, purpose := range names {
				tasks[purpose] = calls[index]
			}
		}
		tasks["classify_ci_failures"] = value.Map{"skill": "dk-workflows:dk-ci-flakes", "options": value.Map{}, "required": true}
	}
	return process, nil
}

func ProcessCall(raw any, defaults value.Map) (value.Map, error) {
	if skill, ok := raw.(string); ok {
		raw = value.Map{"skill": skill}
	}
	call := value.Obj(raw)
	if call == nil {
		return nil, errors.New("missing configured process invocation")
	}
	current := mergeTaskCall(value.Obj(defaults[value.String(call["skill"])]), call)
	if _, err := ParseInvocation(current); err != nil {
		return nil, err
	}
	return current, nil
}
