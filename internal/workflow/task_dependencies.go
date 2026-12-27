package workflow

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// task_dependencies narrows the normal all-prior-groups contract. Only prior
// tasks can be selected, so the configured execution order remains acyclic.
func validateTaskDependencies(parent Request, groups [][]config.Invocation) error {
	bindings := value.Obj(parent.Inputs["task_bindings"])
	raw, hasDependencies := parent.Inputs["task_dependencies"]
	if len(bindings) == 0 && !hasDependencies {
		return nil
	}
	indexes := map[string]int{}
	i := 0
	for g, group := range groups {
		for range group {
			id := fmt.Sprintf("%s/%d", parent.ID, i)
			if i < len(parent.reviewerSlots) {
				id = parent.reviewerSlots[i]
			}
			indexes[id] = g
			i++
		}
	}
	known := func(id string) bool {
		_, active := indexes[id]
		return active || unavailableReviewerSlot(parent, id)
	}
	for id := range bindings {
		tail, direct := strings.CutPrefix(id, parent.ID+"/")
		if !direct || strings.Contains(tail, "/") {
			continue
		}
		if !known(id) {
			return fmt.Errorf("unknown stage binding task %s", id)
		}
	}
	if !hasDependencies {
		return nil
	}
	deps := value.Obj(raw)
	if deps == nil {
		return errors.New("task_dependencies must be an object")
	}
	for id, raw := range deps {
		tail, direct := strings.CutPrefix(id, parent.ID+"/")
		if !direct || strings.Contains(tail, "/") {
			continue
		} // nested controller owns its graph
		if !known(id) {
			return fmt.Errorf("unknown dependency task %s", id)
		}
		list, ok := raw.([]any)
		if !ok {
			return errors.New("task dependency selection must be an array")
		}
		seen := map[string]bool{}
		for _, ref := range list {
			s, ok := ref.(string)
			if !ok || !known(s) || s == id || seen[s] {
				return fmt.Errorf("invalid predecessor of %s", id)
			}
			if !unavailableReviewerSlot(parent, s) && !unavailableReviewerSlot(parent, id) && indexes[s] >= indexes[id] {
				return fmt.Errorf("invalid predecessor of %s", id)
			}
			seen[s] = true
		}
	}
	return nil
}
func selectTaskDependencies(child Request, prior []Outcome) ([]Outcome, error) {
	deps := value.Obj(child.Inputs["task_dependencies"])
	raw, exists := deps[child.ID]
	if !exists {
		return prior, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("invalid task dependency selection")
	}
	selected := make([]Outcome, 0, len(list))
	for _, ref := range list {
		found := false
		for _, out := range prior {
			if out.ID == ref {
				selected = append(selected, out)
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("selected predecessor is unavailable")
		}
	}
	return selected, nil
}

// Plugin run IDs are allocated at admission; callers therefore use relative
// zero-based task slots. Binding once keeps those selectors stable on restart.
func bindTaskDependencies(request Request) (Request, error) {
	raw, exists := request.Inputs["task_dependencies"]
	if !exists {
		return request, nil
	}
	deps := value.Obj(raw)
	if deps == nil {
		return request, errors.New("task_dependencies must be an object")
	}
	bound := value.Map{}
	slot := func(id string) (string, error) {
		tail := strings.TrimPrefix(id, request.ID+"/")
		n, err := strconv.Atoi(tail)
		if err != nil || n < 0 || strconv.Itoa(n) != tail {
			return "", errors.New("task_dependencies requires zero-based direct task slots")
		}
		return request.ID + "/" + tail, nil
	}
	for id, raw := range deps {
		key, err := slot(id)
		if err != nil {
			return request, err
		}
		list, ok := raw.([]any)
		if !ok {
			return request, errors.New("task dependency selection must be an array")
		}
		refs := []any{}
		for _, rawRef := range list {
			ref, ok := rawRef.(string)
			if !ok {
				return request, errors.New("task dependency slot must be a string")
			}
			ref, err = slot(ref)
			if err != nil {
				return request, err
			}
			refs = append(refs, ref)
		}
		if _, duplicate := bound[key]; duplicate {
			return request, fmt.Errorf("duplicate task_dependencies slot %s", key)
		}
		bound[key] = refs
	}
	request.Inputs = value.Merge(request.Inputs, nil)
	request.Inputs["task_dependencies"] = bound
	return request, nil
}

func hasTaskDependencySelection(parent Request) bool {
	for id := range value.Obj(parent.Inputs["task_dependencies"]) {
		tail := strings.TrimPrefix(id, parent.ID+"/")
		if tail != id && !strings.Contains(tail, "/") {
			return true
		}
	}
	return false
}
