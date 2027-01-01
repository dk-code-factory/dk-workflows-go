package config

import (
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const CommitPolicySkill = "dk-workflows:dk-commit-split"

// CommitPolicy reads a single saved domain or resolves the full skill chain.
// The source distinguishes an explicit null override from an absent policy.
func (l Loader) CommitPolicy(repo, upstream, scope string, local value.Map) (value.Map, error) {
	if !value.Text(repo) {
		return nil, errors.New("commit policy requires repository identity")
	}
	fallback := value.Map{"source": "default", "value": nil}
	switch scope {
	case "user", "repo":
		if local != nil {
			return nil, errors.New("local options require effective scope")
		}
		owner := repo
		if scope == "user" {
			owner = ""
		}
		release, err := configlayout.Read(l.Locations, configlayout.Scopes(owner, "", "commit-policy")...)
		if err != nil {
			return nil, err
		}
		defer release()
		saved, paths, err := l.domain(CommitPolicySkill, owner)
		if err != nil {
			return nil, err
		}
		if len(saved) == 0 {
			return fallback, nil
		}
		return value.Map{"source": domainIdentity(owner), "file": paths[0], "value": saved["policy"]}, nil
	case "effective":
		effective, err := l.Effective(CommitPolicySkill, repo, upstream, local)
		if err != nil {
			return nil, err
		}
		origin := effective.Provenance["policy"]
		policy := effective.Options["policy"]
		if origin == "invocation" {
			return value.Map{"source": origin, "value": policy}, nil
		}
		if strings.HasPrefix(origin, "embedded:") {
			return fallback, nil
		}
		if origin == "" {
			return nil, errors.New("missing commit policy provenance")
		}
		for _, owner := range domainOwners("commit-policy", repo, upstream) {
			path, err := l.domainPath("commit-policy", owner)
			if err != nil {
				return nil, err
			}
			if path == origin {
				return value.Map{"source": domainIdentity(owner), "file": path, "value": policy}, nil
			}
		}
		return value.Map{"source": "skill-configuration", "file": origin, "value": policy}, nil
	default:
		return nil, errors.New("commit policy requires effective, user or repo scope")
	}
}
