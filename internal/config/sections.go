package config

import (
	"context"
	"errors"
	"fmt"
	"slices"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/preferences"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Sections reads only requested settings under a shared configuration history lock.
func (l Loader) Sections(ctx context.Context, dir, repo, upstream, pr string, sections []string) (value.Map, error) {
	if len(sections) == 0 {
		return nil, errors.New("select at least one settings section")
	}
	for i, name := range sections {
		if slices.Contains(sections[:i], name) || !(slices.Contains(settingsDomains, name) || name == "pr-partition" || name == "preferences" || name == "instruction-sources") {
			return nil, fmt.Errorf("duplicate or unknown section %q", name)
		}
		if repo == "" && name != "workflow" {
			return nil, errors.New("repository identity required")
		}
		if name == "pr-partition" && pr == "" {
			return nil, errors.New("partition settings require an exact PR")
		}
	}
	release, err := configlayout.Read(l.Locations, configlayout.Scopes(repo, pr, sections...)...)
	if err != nil {
		return nil, err
	}
	defer release()
	result := value.Map{}
	for _, name := range sections {
		var report value.Map
		switch name {
		case "workflow":
			report, err = l.WorkflowSettings(repo, upstream, true)
		case "pr-size":
			report, err = l.PRSize(repo, upstream, "effective")
		case "ci-exceptions":
			report, err = l.CIExceptions(repo)
		case "pr-partition":
			report, err = l.Partition(repo, upstream, pr)
		case "commit-policy":
			report, err = l.CommitPolicy(repo, upstream, "effective", nil)
		case "instruction-sources":
			report, err = l.Instructions(ctx, dir, repo, "", false)
		case "preferences":
			store, e := preferences.New(l.Locations, dir, domainIdentity(repo))
			if e != nil {
				return nil, e
			}
			report, err = store.List()
		default:
			report, err = l.policySection(name, repo, upstream)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		result[name] = report
	}
	return result, nil
}

func (l Loader) policySection(name, repo, upstream string) (value.Map, error) {
	roles, sources := value.Map{}, value.Map{}
	owners := []string{}
	if repo != "" {
		owners = append(owners, repo)
	}
	if upstream != "" && upstream != repo {
		owners = append(owners, upstream)
	}
	for _, owner := range append(owners, "") {
		path, err := l.domainPath(name, owner)
		if err != nil {
			return nil, err
		}
		raw, err := domainBytes(path)
		if err != nil {
			return nil, err
		}
		if raw == nil {
			continue
		}
		v, err := domainValue(name, owner, raw)
		if err != nil {
			return nil, err
		}
		origin := value.Map{"source": domainIdentity(owner), "file": path}
		switch name {
		case "drafting":
			for role, call := range value.Obj(v) {
				if role != "$schema" && sources[role] == nil {
					roles[role] = call
					sources[role] = origin
				}
			}
			continue
		case "rules":
			if len(value.List(value.Obj(v)["rules"])) == 0 {
				continue
			}
		case "completion":
			v = value.Map{"prompt": v}
		}
		origin["value"] = v
		return origin, nil
	}
	switch name {
	case "drafting":
		return value.Map{"value": roles, "sources": sources}, nil
	case "completion":
		const path = "upstream/docs/pr/default-completion.md"
		raw, err := workflows.Assets.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return value.Map{"value": value.Map{"prompt": string(raw)}, "source": "default", "file": path}, nil
	}
	return value.Map{"source": "default", "value": nil}, nil
}
