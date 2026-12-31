package github

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type installation struct {
	app      *App
	gate     servicepolicy.Gate
	identity AppIdentity
}

func (i *installation) IdentityDigest() string { return value.MustDigest(i.identity) }

// Attach requires a durable onboarding identity. Renewals must retain the same
// numeric repository, bot, App and installation even if names are reused.
func (a *App) Attach(ctx context.Context, repo string, gate servicepolicy.Gate, pin string) (servicepolicy.Gate, error) {
	if pin == "" {
		return servicepolicy.Gate{}, errors.New("GitHub App onboarding required")
	}
	g, err := a.access(ctx, repo, gate, false)
	if err != nil {
		return servicepolicy.Gate{}, err
	}
	if value.MustDigest(g.identity) != pin {
		return servicepolicy.Gate{}, errors.New("GitHub App onboarding changed")
	}
	return gate.WithInstallation(&installation{a, gate, g.identity}), nil
}
func (i *installation) current(ctx context.Context) (*grant, error) {
	g, err := i.app.access(ctx, i.identity.Repository, i.gate, false)
	if err != nil {
		return nil, err
	}
	if g.identity != i.identity {
		return nil, errors.New("installation identity changed during renewal")
	}
	return g, nil
}

func (i *installation) GitEnvironment(ctx context.Context, remote string, write bool) ([]string, error) {
	if !strings.EqualFold(remote, "https://"+i.identity.Repository+".git") {
		return nil, errors.New("Git remote outside App installation scope")
	}
	if write {
		if err := servicepolicy.Check(ctx, i.identity.Repository, "push_commits"); err != nil {
			return nil, err
		}
	}
	g, err := i.current(ctx)
	if err != nil {
		return nil, err
	}
	if write && g.permissions["contents"] != "write" {
		return nil, errors.New("installation lacks write access")
	}
	auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.token))
	return []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=4", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1=http.followRedirects", "GIT_CONFIG_VALUE_1=false",
		"GIT_CONFIG_KEY_2=http.sslVerify", "GIT_CONFIG_VALUE_2=true",
		"GIT_CONFIG_KEY_3=http." + remote + ".extraHeader", "GIT_CONFIG_VALUE_3=Authorization: Basic " + auth}, nil
}

// gh resolves credentials from this invocation's environment only. Interactive
// calls retain the normal gh session. Never emulate a human /user endpoint
// with personal credentials when running as an installation.
func (c CLI) appEnvironment(ctx context.Context, method, path string) ([]string, value.Map, error) {
	gate, ok := servicepolicy.Bound(ctx)
	if !ok {
		return nil, nil, nil
	}
	i, ok := gate.Installation().(*installation)
	if !ok || c.Host != "github.com" {
		return nil, nil, errors.New("service requires verified GitHub App access")
	}
	g, err := i.current(ctx)
	if err != nil {
		return nil, nil, err
	}
	if method == "GET" && path == "user" {
		return nil, value.Map{"id": i.identity.BotID, "login": i.app.cfg.Slug + "[bot]", "type": "Bot"}, nil
	}
	prefix := "repos/" + strings.TrimPrefix(i.identity.Repository, "github.com/")
	parsed, err := url.Parse(path)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.Fragment != "" || strings.Contains(parsed.Path, "\\") || strings.Contains("/"+parsed.Path+"/", "/../") || strings.Contains("/"+parsed.Path+"/", "/./") {
		return nil, nil, errors.New("invalid service GitHub path")
	}
	if !(path == "graphql" && method == "POST") && !strings.EqualFold(parsed.Path, prefix) && !strings.HasPrefix(strings.ToLower(parsed.Path), prefix+"/") {
		return nil, nil, errors.New("GitHub route outside enrolled repository")
	}
	return []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GH_TOKEN=" + g.token, "GH_HOST=github.com", "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "HOME=/var/empty", "GH_CONFIG_DIR=/var/empty/dk-workflows-gh", "XDG_STATE_HOME=/var/empty"}, nil, nil
}
