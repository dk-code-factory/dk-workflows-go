package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Invocation struct {
	Skill             string                   `json:"skill,omitempty"`
	Instructions      string                   `json:"instructions,omitempty"`
	Options           value.Map                `json:"options"`
	Agent             value.Map                `json:"agent,omitempty"`
	Required          bool                     `json:"required"`
	Behavior          value.Map                `json:"behavior,omitempty"`
	Schedule          string                   `json:"schedule,omitempty"`
	Role              string                   `json:"role,omitempty"`
	Integrations      []IntegrationRequirement `json:"integrations,omitempty"`
	requiredDefaulted bool
}

func ParseInvocation(v any) (Invocation, error) {
	if s, ok := v.(string); ok {
		v = value.Map{"skill": CanonicalSkill(s)}
	}
	m := value.Obj(v)
	if m == nil {
		return Invocation{}, errors.New("invocation must be a skill or object")
	}
	m = value.Clone(m).(value.Map)
	if s, ok := m["skill"].(string); ok {
		m["skill"] = CanonicalSkill(s)
		if options, exists := m["options"]; exists {
			raw := value.Obj(options)
			if raw == nil {
				return Invocation{}, errors.New("invocation options must be object")
			}
			normalized, e := normalizedOptions(CanonicalSkill(s), raw)
			if e != nil {
				return Invocation{}, e
			}
			m["options"] = normalized
		}
	}
	if e := ValidateSchema("schemas/invocation.schema.json", m); e != nil {
		return Invocation{}, e
	}
	i := Invocation{Skill: CanonicalSkill(value.String(m["skill"])), Instructions: value.String(m["instructions"]), Options: value.Obj(m["options"]), Agent: value.Obj(m["agent"]), Required: true, Behavior: value.Obj(m["behavior"]), Schedule: value.String(m["schedule"])}
	i.Role = value.String(m["role"])
	if raw, present := m["integrations"]; present {
		encoded, err := json.Marshal(raw)
		if err != nil {
			return i, err
		}
		if err = json.Unmarshal(encoded, &i.Integrations); err != nil {
			return i, err
		}
		if err = ValidateIntegrationRequirements(i.Integrations); err != nil {
			return i, err
		}
	}
	if i.Role != "" {
		if err := ValidateRole(i.Role); err != nil {
			return i, err
		}
	}
	if required, ok := m["required"].(bool); ok {
		i.Required = required
	} else {
		i.requiredDefaulted = true
	}
	if i.Options == nil {
		i.Options = value.Map{}
	}
	if i.Skill != "" {
		if e := ValidateOptions(i.Skill, i.Options); e != nil {
			return i, e
		}
	}
	return i, nil
}
func Groups(raw any) ([][]Invocation, error) {
	list, ok := raw.([]any)
	if !ok {
		return nil, errors.New("plan must be an ordered invocation list")
	}
	groups := [][]Invocation{}
	for _, item := range list {
		siblings := []any{item}
		if m := value.Obj(item); m != nil && len(m) == 1 && m["parallel"] != nil {
			var ok bool
			siblings, ok = m["parallel"].([]any)
			if !ok {
				return nil, errors.New("parallel group must be a list")
			}
		} else if a, ok := item.([]any); ok {
			siblings = a
		}
		if len(siblings) == 0 {
			return nil, errors.New("empty parallel group")
		}
		group := []Invocation{}
		for _, sibling := range siblings {
			i, e := ParseInvocation(sibling)
			if e != nil {
				return nil, e
			}
			group = append(group, i)
		}
		groups = append(groups, group)
	}
	return groups, nil
}
func (l Loader) Configured(i Invocation, repository, upstream string) (Invocation, error) {
	if i.Skill == "" {
		return i, nil
	}
	releaseHistory, layoutErr := configlayout.Read(l.Locations, configlayout.Scopes(repository, "")...)
	if layoutErr != nil {
		return i, layoutErr
	}
	defer releaseHistory()
	i.Skill = CanonicalSkill(i.Skill)
	m := value.Map{}
	scopes := []string{""}
	if upstream != "" {
		scopes = append(scopes, upstream)
	}
	if repository != "" {
		scopes = append(scopes, repository)
	}
	for _, scope := range scopes {
		raw, _, e := l.readScope(scope)
		if e != nil {
			return i, e
		}
		settings := value.Obj(value.Obj(raw["skill_defaults"])[i.Skill])
		// Options retain their original scope until Effective resolves domain,
		// legacy and skill settings together. Promoting them here would turn
		// inherited values into invocation overrides.
		metadata := value.Merge(settings, value.Map{})
		delete(metadata, "options")
		m = value.Merge(m, metadata)
	}
	own := value.Map{"skill": i.Skill, "options": i.Options}
	if !i.requiredDefaulted {
		own["required"] = i.Required
	}
	if i.Instructions != "" {
		own["instructions"] = i.Instructions
	}
	if len(i.Agent) > 0 {
		own["agent"] = i.Agent
	}
	if len(i.Behavior) > 0 {
		own["behavior"] = i.Behavior
	}
	if i.Schedule != "" {
		own["schedule"] = i.Schedule
	}
	if i.Role != "" {
		own["role"] = i.Role
	}
	if i.Integrations != nil {
		own["integrations"] = i.Integrations
	}
	merged := value.Merge(m, own)
	configured, err := ParseInvocation(merged)
	configured.Behavior = i.Behavior // scoped role provenance is resolved separately
	return configured, err
}
func (l Loader) Plan(skill, kind, repository, upstream string, options value.Map) ([][]Invocation, Effective, error) {
	if kind != "tasks" && kind != "finalizers" && kind != "reviewers" {
		return nil, Effective{}, errors.New("invalid plan kind")
	}
	effective, e := l.Effective(skill, repository, upstream, options)
	if e != nil {
		return nil, effective, e
	}
	raw, exists := effective.Options[kind]
	if !exists {
		raw = []any{}
	}
	groups, e := Groups(raw)
	if e != nil {
		return nil, effective, e
	}
	for g := range groups {
		for n := range groups[g] {
			if kind != "reviewers" && groups[g][n].Schedule != "" {
				return nil, effective, errors.New("schedule is only supported on reviewer invocations")
			}
			i, e := l.Configured(groups[g][n], repository, upstream)
			if e != nil {
				return nil, effective, e
			}
			if kind != "reviewers" && i.Schedule != "" {
				return nil, effective, errors.New("schedule is only supported on reviewer invocations")
			}
			if i.Skill == skill {
				return nil, effective, fmt.Errorf("recursive configured workflow %s", skill)
			}
			groups[g][n] = i
		}
	}
	return groups, effective, nil
}
func ReasoningEffort(agent value.Map) string {
	return strings.TrimSpace(value.String(agent["reasoning_effort"]))
}
