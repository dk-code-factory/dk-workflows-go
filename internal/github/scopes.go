package github

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// SettingsChain is only for read-only configuration inspection. A fork's
// settings cannot select the repository or permissions used for publication.
type SettingsChain struct {
	Repository string `json:"repository"`
	Upstream   string `json:"upstream,omitempty"`
	Source     string `json:"source"`
}

func (s SettingsChain) Keys(scope string) ([]string, error) {
	if s.Repository == "" {
		return nil, errors.New("repository identity required")
	}
	switch scope {
	case "user":
		return []string{"user"}, nil
	case "repo":
		return []string{s.Repository}, nil
	case "effective":
		keys := []string{s.Repository}
		if s.Upstream != "" && s.Upstream != s.Repository {
			keys = append(keys, s.Upstream)
		}
		return append(keys, "user"), nil
	default:
		return nil, errors.New("scope must be effective, repo or user")
	}
}

// ResolveSettingsChain explicitly discovers the fork parent. Ordinary
// RepositoryContext callers stay offline and retain the base PR identity.
func ResolveSettingsChain(ctx context.Context, dir, repository, pr, upstream string, offline bool) (SettingsChain, error) {
	if pr != "" {
		if offline || upstream != "" {
			return SettingsChain{}, errors.New("PR scope requires live metadata and derives upstream from the base")
		}
		base, err := PRRepository(repository, pr)
		if err != nil {
			return SettingsChain{}, err
		}
		return liveSettingsChain(ctx, CLI{Host: strings.Split(base, "/")[0], Directory: dir}, base, pr)
	}
	repo, parent := repository, upstream
	if err := ctx.Err(); err != nil {
		return SettingsChain{}, err
	}
	if repo == "" {
		var err error
		repo, parent, err = RepositoryContext(ctx, dir, "", "", upstream)
		if err != nil {
			return SettingsChain{}, err
		}
	}
	if repo == "" {
		root, err := filepath.Abs(dir)
		if err != nil {
			return SettingsChain{}, err
		}
		root, err = filepath.EvalSymlinks(root)
		if err != nil {
			return SettingsChain{}, err
		}
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			return SettingsChain{}, errors.New("settings directory unavailable")
		}
		repo = "path:" + root
	}
	if strings.HasPrefix(repo, "path:") {
		if !filepath.IsAbs(strings.TrimPrefix(repo, "path:")) {
			return SettingsChain{}, errors.New("absolute settings path required")
		}
		return SettingsChain{Repository: repo, Source: "path"}, nil
	}
	identity, err := tasks.RepositoryIdentity(repo)
	if err != nil {
		return SettingsChain{}, err
	}
	repo = value.String(identity["repository"])
	if parent != "" {
		parsed, err := tasks.RepositoryIdentity(parent)
		if err != nil {
			return SettingsChain{}, err
		}
		parent = value.String(parsed["repository"])
		if parent != repo {
			return SettingsChain{Repository: repo, Upstream: parent, Source: "upstream"}, nil
		}
	}
	if offline {
		return SettingsChain{Repository: repo, Source: "offline"}, nil
	}
	return liveSettingsChain(ctx, CLI{Host: strings.Split(repo, "/")[0], Directory: dir}, repo, "")
}

func liveSettingsChain(ctx context.Context, api API, repo, pr string) (SettingsChain, error) {
	host, name, _ := strings.Cut(repo, "/")
	if pr != "" {
		p, err := pullSubject(repo, pr)
		if err != nil {
			return SettingsChain{}, err
		}
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		raw, err := api.Call(call, "GET", fmt.Sprintf("repos/%s/pulls/%d", p.Repository, p.Number), nil)
		if err != nil {
			return SettingsChain{}, err
		}
		p, err = decodePullMetadata(repo, pr, raw)
		if err != nil || !p.lifecycleComplete || p.HeadRepository == "" {
			return SettingsChain{}, errors.Join(err, errors.New("PR settings require verified head and base repositories"))
		}
		chain := SettingsChain{Repository: strings.ToLower(host + "/" + p.HeadRepository), Source: "pull_request"}
		if chain.Repository != repo {
			chain.Upstream = repo
		}
		return chain, nil
	}
	call, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := api.Call(call, "GET", "repos/"+name, nil)
	if ctx.Err() != nil {
		return SettingsChain{}, ctx.Err()
	}
	result := SettingsChain{Repository: repo, Source: "parent_unavailable"}
	if err != nil {
		return result, nil
	}
	m := value.Obj(raw)
	if !strings.EqualFold(value.String(m["full_name"]), name) {
		return SettingsChain{}, errors.New("GitHub repository differs from settings subject")
	}
	fork, known := m["fork"].(bool)
	if !known {
		return result, nil
	}
	if !fork {
		result.Source = "not_fork"
		return result, nil
	}
	parent := value.String(value.Obj(m["parent"])["full_name"])
	if parent == "" {
		return result, nil
	}
	identity, err := tasks.RepositoryIdentity(host + "/" + parent)
	if err != nil || !strings.EqualFold(value.String(identity["repository"]), host+"/"+parent) || value.String(identity["repository"]) == repo {
		return SettingsChain{}, errors.New("invalid fork parent identity")
	}
	result.Upstream = value.String(identity["repository"])
	result.Source = "github_parent"
	return result, nil
}
