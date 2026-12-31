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
	release, err := configlayout.Read(l.Locations)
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
	patch := value.Map{"skill_defaults": value.Map{skill: value.Map{"options": value.Clone(options)}}}
	a := Admission{ID: "cfg-" + value.MustDigest([]string{id, ask, scope, skill})[:32], Request: ask, Quote: ask, Source: "user:workflow", Scope: scope, Expected: value.MustDigest(raw), Domain: "settings", Patch: patch}
	if err := validateScope(admissionNext(a, raw)); err != nil {
		return Admission{}, err
	}
	return a, nil
}

// ScopeRevisions binds proposals to raw settings, including values shadowed by
// higher-precedence scopes, without handing the entire settings files to a model.
func (l Loader) ScopeRevisions(repository, upstream string) (value.Map, error) {
	release, err := configlayout.Read(l.Locations)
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
