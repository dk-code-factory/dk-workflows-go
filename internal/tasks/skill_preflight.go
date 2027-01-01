package tasks

import (
	"errors"
	"fmt"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SkillCalls resolves locations without preparing a task or opening a
// provider. Repeated siblings are independent occurrences.
func SkillCalls(loader config.Loader, repo, upstream, skill, stage string, opts value.Map, workflow any) ([]any, error) {
	if stage != "" && stage != "alternatives" && stage != "review" && stage != "finalizers" {
		return nil, errors.New("unknown preflight stage")
	}
	skill = config.CanonicalSkill(skill)
	calls := []any{}
	active := map[string]bool{}
	catalog := config.Catalog()
	var visit func(any, string, value.Map) error
	visit = func(raw any, location string, policy value.Map) error {
		call, err := loader.TaskCall(raw, repo, upstream)
		if err != nil {
			return fmt.Errorf("%s: %w", location, err)
		}
		name := config.CanonicalSkill(value.String(call["skill"]))
		settings := value.Obj(call["options"])
		if location == skill && workflow != nil {
			selected, err := resolveTaskPlan(loader, repo, upstream, name, "reviewers", opts, workflow)
			if err != nil {
				return err
			}
			settings, call = selected.settings, selected.parent
		} else if name != "" {
			effective, err := loader.Effective(name, repo, upstream, settings)
			if err != nil {
				return err
			}
			settings = effective.Options
			if name == reviewerRunner && policy != nil {
				settings, err = composeReviewers(loader, repo, upstream, settings, policy)
				if err != nil {
					return err
				}
			}
		}
		signature := value.MustDigest(value.Map{"skill": name, "settings": settings})
		if active[signature] {
			return fmt.Errorf("recursive skill configuration at %s", location)
		}
		active[signature] = true
		defer delete(active, signature)
		calls = append(calls, value.Map{"location": location, "invocation": call})
		keys := []string{"reviewers"}
		if slices.Contains(catalog, name) {
			keys = []string{"tasks", "finalizers", "reviewers"}
		}
		owner := name == fixOwner || name == reviewOwner
		if owner {
			alt := value.Obj(settings["alternatives"])
			if (stage == "" || stage == "alternatives") && alt["enabled"] == true {
				selected := value.String(alt["review_skill"])
				if err := visit(value.Map{"skill": selected, "required": true}, location+"/alternatives", nil); err != nil {
					return err
				}
				assessed := "dk-workflows:dk-pr-alternatives"
				if name == fixOwner {
					assessed = "dk-workflows:dk-issue-alternatives"
				}
				if selected != assessed {
					if err := visit(value.Map{"skill": assessed, "required": true}, location+"/assessed-alternatives", nil); err != nil {
						return err
					}
				}
			}
			switch stage {
			case "alternatives":
				keys = nil
			case "review":
				keys = []string{"tasks"}
			case "finalizers":
				keys = []string{"finalizers"}
			}
		}
		for _, key := range keys {
			plan, ok := settings[key]
			if !ok {
				continue
			}
			groups, err := config.Groups(plan)
			if err != nil {
				return fmt.Errorf("%s/%s: %w", location, key, err)
			}
			flat, err := flatCalls(plan)
			if err != nil {
				return err
			}
			var extra value.Map
			if owner && key == "tasks" {
				extra = value.Obj(settings["simplification"])
			}
			index := 0
			for i, group := range groups {
				for j := range group {
					if err := visit(flat[index], fmt.Sprintf("%s/%s/%d/%d", location, key, i, j), extra); err != nil {
						return err
					}
					index++
				}
			}
		}
		if name == "dk-workflows:dk-pr-iter" {
			routes := value.Obj(settings["routes"])
			for _, route := range []string{"own_pr", "other_pr"} {
				if err := visit(routes[route], location+"/routes/"+route, nil); err != nil {
					return err
				}
			}
		}
		if name == "dk-workflows:dk-commit-split" && settings["policy"] != nil {
			p := value.Obj(settings["policy"])
			if len(p) != 1 || p["prompt"] == nil {
				return visit(settings["policy"], location+"/policy", nil)
			}
		}
		return nil
	}
	if err := visit(value.Map{"skill": skill, "options": value.Merge(opts, value.Map{}), "required": true}, skill, nil); err != nil {
		return nil, err
	}
	return calls, nil
}
