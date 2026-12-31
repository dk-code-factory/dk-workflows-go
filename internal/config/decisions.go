package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ConfigureDecisionOptions admits one exact structured change, preserving all
// unrelated settings and an immutable preimage. Inspection never initializes a
// scope, and changed settings require the caller to refresh its expected digest.
func (l Loader) ConfigureDecisionOptions(ctx context.Context, repository, expected string, options value.Map) (value.Map, error) {
	if expected == "" {
		return nil, errors.New("configuration admission requires expected digest of the current raw scope (empty object for absent scope)")
	}
	if err := ValidateOptions(RepoDecisions, options); err != nil {
		return nil, err
	}
	if _, _, err := l.ReadScope(repository); err != nil {
		return nil, err
	}
	path, err := l.ScopePath(repository)
	if err != nil {
		return nil, err
	}
	releaseHistory, err := configlayout.Write(ctx, l.Locations, configlayout.Scopes(repository, "")...)
	if err != nil {
		return nil, err
	}
	defer releaseHistory()
	if _, err = l.checkPending([]string{path}, ""); err != nil {
		return nil, err
	}
	unlock, err := storage.Lock(ctx, path+".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	raw, err := storage.Read(path)
	if errors.Is(err, os.ErrNotExist) {
		raw = value.Map{}
	} else if err != nil {
		return nil, err
	}
	before := value.MustDigest(raw)
	if before != expected {
		return nil, errors.New("configuration changed since admission was prepared")
	}
	next := value.Clone(raw).(value.Map)
	defaults := value.Obj(next["skill_defaults"])
	if defaults == nil {
		defaults = value.Map{}
		next["skill_defaults"] = defaults
	}
	selected := value.Obj(defaults[RepoDecisions])
	if selected == nil {
		selected = value.Map{}
		defaults[RepoDecisions] = selected
	}
	selected["options"] = value.Clone(options)
	if err = validateScope(next); err != nil {
		return nil, err
	}
	root, err := l.Locations.Path("tasks")
	if err != nil {
		return nil, err
	}
	history := filepath.Join(root, "configuration-history", value.MustDigest(path), before+".json")
	if err = storage.Write(history, raw); err != nil {
		return nil, err
	}
	if err = storage.Write(path, next); err != nil {
		return nil, err
	}
	return value.Map{"previous": before, "current": value.MustDigest(next), "path": path, "options": options}, nil
}

const RepoDecisions = "dk-workflows:dk-repo-decisions"

func decisionDefaults() value.Map {
	return value.Map{"budget": 100, "sources": []any{"git", "github"}, "authority": value.Map{"kinds": []any{"agreement", "maintainer", "user"}, "authors": []any{}}}
}
func validateDecisionOptions(m value.Map) error {
	for k, v := range m {
		switch k {
		case "budget":
			if !value.Equal(v, value.Int(v)) || value.Int(v) < 1 || value.Int(v) > 10000 {
				return errors.New("decision budget must be 1..10000")
			}
		case "sources":
			a, ok := v.([]any)
			if !ok || len(a) == 0 {
				return errors.New("decision sources must be a nonempty array")
			}
			seen := map[string]bool{}
			for _, x := range a {
				s, ok := x.(string)
				if !ok || (s != "git" && s != "github") || seen[s] {
					return errors.New("unsupported or duplicate decision source")
				}
				seen[s] = true
			}
		case "authority":
			a := value.Obj(v)
			if a == nil {
				return errors.New("decision authority must be an object")
			}
			for k, list := range a {
				if k != "kinds" && k != "authors" {
					return errors.New("unsupported authority option")
				}
				xs, ok := list.([]any)
				if !ok {
					return errors.New("authority option must be an array")
				}
				for _, x := range xs {
					s, ok := x.(string)
					if !ok || s == "" {
						return errors.New("authority entries must be nonempty strings")
					}
					if k == "kinds" && s != "agreement" && s != "maintainer" && s != "user" {
						return errors.New("code/comment evidence cannot be upgraded to authority")
					}
				}
			}
		default:
			return errors.New("unsupported repository-decision option: " + k)
		}
	}
	return nil
}
