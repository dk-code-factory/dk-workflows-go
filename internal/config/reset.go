package config

import (
	"errors"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SkillReset removes one local override so the inherited value becomes visible.
// Null behavior fields have separate semantics and remain ordinary edits.
type SkillReset struct {
	Skill  string `json:"skill"`
	Target string `json:"target"`
	Role   string `json:"role,omitempty"`
}

func (r SkillReset) validate() error {
	if !slices.Contains(Catalog(), r.Skill) {
		return errors.New("reset requires a bundled skill")
	}
	switch r.Target {
	case "options":
		if r.Role == "" {
			return nil
		}
	case "behavior":
		roles, err := Roles(r.Skill)
		if err != nil {
			return err
		}
		if roles[r.Role] != "" {
			return nil
		}
	}
	return errors.New("reset requires options without a role or behavior with one installed role")
}

func (l Loader) PrepareReset(id, ask, scope, skill string, raw value.Map) (Admission, error) {
	r := SkillReset{Skill: skill, Target: value.String(raw["target"])}
	if role, ok := raw["role"]; ok {
		if !value.Text(role) {
			return Admission{}, errors.New("invalid reset role")
		}
		r.Role = value.String(role)
	}
	for key := range raw {
		if key != "target" && key != "role" {
			return Admission{}, errors.New("unexpected reset field")
		}
	}
	if !value.Text(ask) {
		return Admission{}, errors.New("expected original request and exact reset target")
	}
	if err := r.validate(); err != nil {
		return Admission{}, err
	}
	return l.prepareSkillEdit(id, ask, scope, skill, nil, &r)
}

// project removes legacy and canonical copies together. Record just the
// removed settings, in stable order, for exact journal reconciliation.
func (r SkillReset) project(raw value.Map) (value.Map, []any) {
	next := value.Clone(raw).(value.Map)
	defaults := value.Obj(next["skill_defaults"])
	names := []string{}
	for name := range defaults {
		if CanonicalSkill(name) == r.Skill {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	before := []any{}
	for _, name := range names {
		entry := value.Obj(defaults[name])
		parent, key := entry, r.Target
		path := []string{"skill_defaults", name, r.Target}
		if r.Target == "behavior" {
			parent, key = value.Obj(entry["behavior"]), r.Role
			path = append(path, r.Role)
		}
		old, ok := parent[key]
		if !ok {
			continue
		}
		before = append(before, value.Map{"path": path, "present": true, "value": old})
		delete(parent, key)
		if r.Target == "behavior" && len(parent) == 0 {
			delete(entry, "behavior")
		}
		if len(entry) == 0 {
			delete(defaults, name)
		}
	}
	return next, before
}
