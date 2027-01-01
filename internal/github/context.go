package github

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

var remotePart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
var remoteHost = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// RemoteIdentity parses common native Git HTTPS/SSH remotes without preserving
// credentials or consulting the network. Unsupported URL forms are rejected.
func RemoteIdentity(remote string) (string, error) {
	remote = strings.TrimSpace(remote)
	if !strings.Contains(remote, "://") && strings.HasPrefix(remote, "git@") {
		rest := strings.TrimPrefix(remote, "git@")
		colon := strings.IndexByte(rest, ':')
		if colon < 0 {
			return "", errors.New("unsupported Git remote")
		}
		remote = "ssh://git@" + rest[:colon] + "/" + rest[colon+1:]
	}
	u, err := url.Parse(remote)
	if err != nil {
		return "", errors.New("unsupported Git remote")
	}
	if (u.Scheme != "https" && u.Scheme != "ssh") || u.RawQuery != "" || u.Fragment != "" || !remoteHost.MatchString(u.Host) || u.RawPath != "" {
		return "", errors.New("canonical HTTPS or SSH Git remote required")
	}
	parts := strings.Split(strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), "/")
	if len(parts) != 2 {
		return "", errors.New("Git remote requires owner/repository")
	}
	for _, p := range parts {
		if !remotePart.MatchString(p) || p == "." || p == ".." {
			return "", errors.New("invalid remote repository identity")
		}
	}
	return strings.ToLower(u.Host + "/" + strings.Join(parts, "/")), nil
}

// RepositoryContext reuses the same identities as the saved configuration. A PR
// URL wins over origin; an explicit contradictory repository is an error.
func RepositoryContext(ctx context.Context, directory, repository, pr, upstream string) (string, string, error) {
	var err error
	repository, err = PRRepository(repository, pr)
	if err != nil {
		return "", "", err
	}
	if repository == "" {
		if remote, err := tasks.Git(ctx, directory, "remote", "get-url", "origin"); err == nil {
			var err error
			repository, err = RemoteIdentity(string(remote))
			if err != nil {
				return "", "", err
			}
		} else if root, err := tasks.Git(ctx, directory, "rev-parse", "--show-toplevel"); err == nil {
			absolute, err := filepath.EvalSymlinks(strings.TrimSpace(string(root)))
			if err != nil {
				return "", "", err
			}
			repository = "path:" + absolute
		}
	}
	if upstream == "" {
		if remote, err := tasks.Git(ctx, directory, "remote", "get-url", "upstream"); err == nil {
			var err error
			upstream, err = RemoteIdentity(string(remote))
			if err != nil {
				return "", "", err
			}
		}
	}
	return repository, upstream, ctx.Err()
}

// PRRepository resolves an explicit subject without consulting ambient remotes.
func PRRepository(repository, pr string) (string, error) {
	if pr != "" {
		u, err := url.Parse(pr)
		if err != nil {
			return "", err
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 4 {
			return "", errors.New("canonical PR URL required")
		}
		inferred := strings.ToLower(u.Host + "/" + parts[0] + "/" + parts[1])
		subject, err := tasks.Identity(inferred, pr)
		if err != nil {
			return "", err
		}
		if repository != "" && strings.ToLower(strings.TrimPrefix(repository, "remote:")) != inferred {
			return "", errors.New("explicit repository disagrees with PR URL")
		}
		repository = subject["repository"].(string)
	}
	return repository, nil
}
