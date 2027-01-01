package workflow

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// StageBinding limits the source and named evidence delivered to a semantic
// assignment. A nil selector consumes everything; an empty selector consumes
// nothing. Dependency results and governing decisions cannot be deselected.
type StageBinding struct {
	Paths  *[]string `json:"paths,omitempty"`
	Inputs *[]string `json:"inputs,omitempty"`
}

func bindTaskBindings(request Request) (Request, error) {
	raw, exists := request.Inputs["task_bindings"]
	if !exists {
		return request, nil
	}
	bindings := value.Obj(raw)
	if bindings == nil {
		return request, errors.New("task_bindings must be an object")
	}
	bound := value.Map{}
	for slot, raw := range bindings {
		tail := strings.TrimPrefix(slot, request.ID+"/")
		n, err := strconv.Atoi(tail)
		if err != nil || n < 0 || strconv.Itoa(n) != tail {
			return request, errors.New("task_bindings requires zero-based direct task slots")
		}
		if _, err := parseStageBinding(raw); err != nil {
			return request, err
		}
		key := request.ID + "/" + tail
		if _, duplicate := bound[key]; duplicate {
			return request, fmt.Errorf("duplicate task_bindings slot %s", key)
		}
		bound[key] = raw
	}
	request.Inputs = value.Merge(request.Inputs, nil)
	request.Inputs["task_bindings"] = value.Clone(bound)
	return request, nil
}

func stringSelection(raw any) (*[]string, error) {
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("stage binding selection must be an array")
	}
	selected := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		s, ok := item.(string)
		if !ok || s == "" || !utf8.ValidString(s) || seen[s] {
			return nil, errors.New("stage binding requires distinct nonempty UTF-8 strings")
		}
		seen[s] = true
		selected = append(selected, s)
	}
	return &selected, nil
}

func parseStageBinding(raw any) (*StageBinding, error) {
	m := value.Obj(raw)
	if m == nil {
		return nil, errors.New("task binding must be an object")
	}
	b := &StageBinding{}
	for key, raw := range m {
		selection, err := stringSelection(raw)
		if err != nil {
			return nil, err
		}
		switch key {
		case "paths":
			for _, path := range *selection {
				if filepath.IsAbs(path) || strings.ContainsRune(path, 0) || filepath.ToSlash(filepath.Clean(path)) != path || path == "." || path == ".." || strings.HasPrefix(path, "../") {
					return nil, errors.New("stage source paths must be clean repository-relative paths")
				}
				for _, part := range strings.Split(path, "/") {
					if part == ".git" {
						return nil, errors.New("stage source paths cannot select Git administrative data")
					}
				}
			}
			b.Paths = selection
		case "inputs":
			b.Inputs = selection
		default:
			return nil, fmt.Errorf("unknown stage binding field %s", key)
		}
	}
	return b, nil
}

func bindStageInputs(request Request) (Request, error) {
	bindings := value.Obj(request.Inputs["task_bindings"])
	if raw, exists := bindings[request.ID]; exists {
		binding, err := parseStageBinding(raw)
		if err != nil {
			return request, err
		}
		request.Binding = binding
	}
	inputs := value.Merge(request.Inputs, value.Map{})
	delete(inputs, "task_bindings")
	delete(inputs, "task_dependencies")
	if !request.hasControllerEvidence(decisionHandoffField) {
		delete(inputs, decisionHandoffField)
	}
	if !request.hasControllerEvidence(integrationEvidenceKey) {
		delete(inputs, integrationEvidenceKey)
	}
	if request.Binding != nil && request.Binding.Inputs != nil {
		selected := value.Map{}
		for _, key := range append(append([]string{}, *request.Binding.Inputs...), "previous", "tasks", "run_start", "review_context", "repository_decisions", "development_alternatives", decisionHandoffField, integrationEvidenceKey) {
			if v, exists := inputs[key]; exists {
				selected[key] = v
			}
		}
		inputs = selected
	}
	request.Inputs = inputs
	return request, nil
}

func sourceSelected(name string, paths *[]string) bool {
	if paths == nil {
		return true
	}
	name = filepath.ToSlash(filepath.Clean(name))
	for _, path := range *paths {
		if name == path || strings.HasPrefix(name, path+"/") {
			return true
		}
	}
	return false
}

func sourcePaths(request Request) *[]string {
	if request.Binding != nil {
		return request.Binding.Paths
	}
	return nil
}

func inputSelected(request Request, key string) bool {
	if request.Binding == nil || request.Binding.Inputs == nil {
		return true
	}
	for _, selected := range *request.Binding.Inputs {
		if selected == key {
			return true
		}
	}
	return false
}

func needsRefresh(id string, cause error) (Outcome, error) {
	err := fmt.Errorf("stage needs-refresh: %w", cause)
	return Outcome{ID: id, State: "blocked", Error: err.Error(), Report: value.Map{"complete": false, "freshness": "needs-refresh"}}, err
}

// Assignment identity remains stable as predecessor and live evidence changes.
// The accepted root request still pins original instructions and selectors;
// consumed evidence is independently captured before admission and acceptance.
func stageIdentity(request Request) Request {
	request.Inputs = nil
	return request
}
