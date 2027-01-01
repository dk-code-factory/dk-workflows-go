package config

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func skillDomainEdit(domain string) bool { return domain == "skill" || domain == "behavior" }

// projectSkillDomain applies one typed edit to a workflow store. Option sets
// replace the option object. A behavior set updates just the supplied fields.
func projectSkillDomain(op value.Map, raw []byte) ([]byte, error) {
	skill := CanonicalSkill(value.String(op["skill"]))
	target := SkillReset{Skill: skill, Target: "options"}
	if op["domain"] == "behavior" {
		target.Target, target.Role = "behavior", value.String(op["role"])
	}
	if err := target.validate(); err != nil {
		return nil, err
	}
	for key := range op {
		if key != "domain" && key != "action" && key != "scope" && key != "skill" && !(key == "role" && target.Target == "behavior") && !(key == "value" && op["action"] == "set") {
			return nil, errors.New("unexpected skill or behavior field")
		}
	}
	saved, err := domainValue("workflow", "", raw)
	if err != nil {
		return nil, err
	}
	settings := value.Obj(saved)
	if settings == nil {
		settings = value.Map{}
	}
	var next value.Map
	switch op["action"] {
	case "reset":
		if raw == nil {
			return nil, nil
		}
		next, _ = target.project(settings)
	case "set":
		v := value.Obj(op["value"])
		if v == nil {
			return nil, errors.New("skill and behavior values must be objects")
		}
		edit := value.Map{}
		if target.Target == "behavior" {
			roles := value.Map{target.Role: v}
			if err := validateBehavior(skill, roles); err != nil {
				return nil, err
			}
			edit["behavior"] = roles
		} else {
			normalized, err := normalizedOptions(skill, v)
			if err != nil {
				return nil, err
			}
			if err = ValidateOptions(skill, normalized); err != nil {
				return nil, err
			}
			edit["options"] = normalized
		}
		patch := skillPatch(settings, skill, edit)
		next = value.Merge(settings, patch)
		if target.Target == "options" {
			for name, entry := range value.Obj(patch["skill_defaults"]) {
				value.Obj(value.Obj(next["skill_defaults"])[name])["options"] = value.Obj(entry)["options"]
			}
		}
	default:
		return nil, errors.New("skill and behavior operations require set or reset")
	}
	if err = validateScope(next); err != nil {
		return nil, err
	}
	result, err := value.Canonical(next)
	if err != nil {
		return nil, err
	}
	return append(result, '\n'), nil
}

func skillChanges(op, old value.Map) ([]any, error) {
	raw, err := value.Canonical(old)
	if err != nil {
		return nil, err
	}
	if old == nil {
		raw = nil
	}
	next, err := projectSkillDomain(op, raw)
	if err != nil {
		return nil, err
	}
	v, err := domainValue("workflow", "", next)
	if err != nil {
		return nil, err
	}
	return workflowChanges(old, value.Obj(v), nil), nil
}
