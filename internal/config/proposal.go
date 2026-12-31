package config

import (
	"errors"
	"slices"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// PrepareOptions builds a reviewable operation. The native proposal can only
// supply options for the selected skill. Go binds the request and raw revision.
func (l Loader) PrepareOptions(id, ask, scope, skill string, options value.Map) (Admission, error) {
	if !value.Text(ask) || !slices.Contains(Catalog(), skill) || len(options) == 0 {
		return Admission{}, errors.New("expected original request, bundled skill and nonempty options")
	}
	normalized, err := normalizedOptions(skill, options)
	if err != nil {
		return Admission{}, err
	}
	return l.prepareSkillEdit(id, ask, scope, skill, value.Map{"options": normalized}, nil)
}

// PrepareBehavior targets one installed role. The original request and exact
// override or append text are retained for review before admission.
func (l Loader) PrepareBehavior(id, ask, scope, skill string, behavior value.Map) (Admission, error) {
	if !value.Text(ask) || !slices.Contains(Catalog(), skill) || len(behavior) != 1 {
		return Admission{}, errors.New("expected an original request, bundled skill and single behavior role")
	}
	if err := validateBehavior(skill, behavior); err != nil {
		return Admission{}, err
	}
	for _, fields := range behavior {
		if len(value.Obj(fields)) == 0 {
			return Admission{}, errors.New("behavior edit requires override or append")
		}
	}
	return l.prepareSkillEdit(id, ask, scope, skill, value.Map{"behavior": value.Clone(behavior)}, nil)
}

func (l Loader) prepareSkillEdit(id, ask, scope, skill string, edit value.Map, reset *SkillReset) (Admission, error) {
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(scope, "")...)
	if err != nil {
		return Admission{}, err
	}
	defer release()
	path, err := l.ScopePath(scope)
	if err != nil {
		return Admission{}, err
	}
	raw, err := rawScope(path)
	if err != nil {
		return Admission{}, err
	}
	if err = validateScope(raw); err != nil {
		return Admission{}, err
	}
	patch := value.Map{}
	if reset == nil {
		patch = skillPatch(raw, skill, edit)
	}
	a := Admission{ID: "cfg-" + value.MustDigest([]string{id, ask, scope, skill})[:32], Request: ask, Quote: ask, Source: "user:workflow", Scope: scope, Expected: value.MustDigest(raw), Domain: "settings", Patch: patch, Reset: reset}
	if err := validateScope(admissionNext(a, raw)); err != nil {
		return Admission{}, err
	}
	return a, nil
}

func skillPatch(raw value.Map, skill string, edit value.Map) value.Map {
	defaults := value.Obj(raw["skill_defaults"])
	normalized := value.Obj(edit["options"])
	if skill == "dk-workflows:dk-pr-fix" || skill == "dk-workflows:dk-pr-review" {
		saved := value.Obj(value.Obj(defaults[skill])["options"])
		retainAlias(saved, normalized, "architecture", "alternatives")
		retainAlias(value.Obj(saved["permissions"]), value.Obj(normalized["permissions"]), "edit_architecture_decisions", "edit_alternatives_decisions")
	}
	entries := value.Map{skill: edit}
	for old, current := range aliases {
		if current == skill {
			retainAlias(defaults, entries, old, current)
		}
	}
	return value.Map{"skill_defaults": entries}
}

// ScopeRevisions binds proposals to raw settings, including values shadowed by
// higher-precedence scopes, without handing the entire settings files to a model.
func (l Loader) ScopeRevisions(repository, upstream string) (value.Map, error) {
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repository, "")...)
	if err != nil {
		return nil, err
	}
	defer release()
	revisions := value.Map{}
	for _, scope := range []string{"", upstream, repository} {
		if _, ok := revisions[scope]; ok {
			continue
		}
		path, err := l.ScopePath(scope)
		if err != nil {
			return nil, err
		}
		raw, err := rawScope(path)
		if err != nil {
			return nil, err
		}
		revisions[scope] = value.MustDigest(raw)
	}
	return revisions, nil
}

// retainAlias edits a validated scope in its existing spelling. If both names
// were saved with equal values, keep both in sync for the next reader.
func retainAlias(saved, patch value.Map, old, current string) {
	if _, ok := saved[old]; !ok {
		return
	}
	change, ok := patch[current]
	if !ok {
		return
	}
	patch[old] = value.Clone(change)
	if _, ok := saved[current]; !ok {
		delete(patch, current)
	}
}
