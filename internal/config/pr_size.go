package config

import (
	"errors"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const sizeSkill = "dk-workflows:dk-pr-split"

// PRSize reports one saved layer over defaults, or all effective settings
// including skill overrides. Even a shadowed file participates in freshness.
func (l Loader) PRSize(repository, upstream, selection string) (value.Map, error) {
	owners := map[string]string{"user": "", "repo": repository, "upstream": upstream}
	if owner, ok := owners[selection]; selection != "effective" && (!ok || selection != "user" && owner == "") {
		return nil, errors.New("PR size requires an available effective, user, upstream or repo scope")
	}
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repository, "", "pr-size")...)
	if err != nil {
		return nil, err
	}
	defer release()
	options, err := Defaults(sizeSkill)
	if err != nil {
		return nil, err
	}
	settings := value.Map{}
	for key, v := range options {
		settings[key] = value.Map{"value": v, "source": "default", "file": nil}
	}
	sources := []any{}
	seen := map[string]bool{}
	record := func(level, path string, raw []byte) {
		if seen[path] {
			return
		}
		seen[path] = true
		row := value.Map{"source": level, "file": path, "sha256": nil}
		if raw != nil {
			row["sha256"] = value.Hash(raw)
		}
		sources = append(sources, row)
	}
	for _, level := range []string{"user", "upstream", "repo"} {
		owner := owners[level]
		if selection != "effective" && selection != level || level != "user" && owner == "" {
			continue
		}
		path, err := l.domainPath("pr-size", owner)
		if err != nil {
			return nil, err
		}
		raw, err := domainBytes(path)
		if err != nil {
			return nil, err
		}
		record(level, path, raw)
		saved, err := domainValue("pr-size", owner, raw)
		if err != nil {
			return nil, err
		}
		for key, v := range value.Obj(value.Obj(saved)["pr_size"]) {
			options[key] = v
			settings[key] = value.Map{"value": v, "source": level, "file": path}
		}
	}
	if selection == "effective" {
		effective, err := l.Effective(sizeSkill, repository, upstream, nil)
		if err != nil {
			return nil, err
		}
		for _, path := range effective.Checked {
			if seen[path] {
				continue
			}
			var raw []byte
			if asset, ok := strings.CutPrefix(path, "embedded:"); ok {
				raw, err = workflows.Assets.ReadFile("upstream/" + asset)
			} else {
				raw, err = domainBytes(path)
			}
			if err != nil {
				return nil, err
			}
			record("skill-configuration", path, raw)
		}
		for key := range options {
			origin := effective.Provenance[key]
			v := effective.Options[key]
			row := value.Obj(settings[key])
			if !strings.HasPrefix(origin, "embedded:") && origin != row["file"] {
				row["source"], row["file"] = "skill-configuration", origin
			}
			row["value"], options[key] = v, v
		}
	}
	return value.Map{"pr_size": options, "settings": settings, "sources": sources, "fingerprint": value.MustDigest(sources)}, nil
}
