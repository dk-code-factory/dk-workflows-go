package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

// Resolve the checkout separately from the URL. The latter always identifies
// the base repository, even when the checkout belongs to the contributor.
func upgradeOwner(ctx context.Context, directory, repository, upstream, pr string) (config.UpgradeContext, error) {
	var owner config.UpgradeContext
	checkout, err := filepath.Abs(directory)
	if err != nil {
		return owner, err
	}
	origin, inherited, err := github.RepositoryContext(ctx, checkout, "", "", "")
	if err != nil {
		return owner, err
	}
	if repository == "" {
		repository = origin
	}
	owner = config.UpgradeContext{Checkout: checkout, Origin: origin, Repository: repository, Upstream: upstream, PR: pr}
	if owner.Upstream == "" {
		owner.Upstream = inherited
	}
	if pr == "" {
		return owner, nil
	}
	base, _, err := github.RepositoryContext(ctx, checkout, "", pr, inherited)
	if err != nil {
		return owner, err
	}
	subject, err := tasks.Identity(base, pr)
	if err != nil || subject["pr"] != pr {
		return owner, errors.New("canonical upgrade PR required")
	}
	if base != strings.TrimPrefix(strings.ToLower(repository), "remote:") {
		if upstream != "" && strings.TrimPrefix(strings.ToLower(upstream), "remote:") != base {
			return owner, errors.New("fork upgrade upstream must match the PR base")
		}
		owner.Upstream = base
	}
	// The installed baseline only checks shared history. It needs no network.
	if configlayout.Revision == configlayout.Baseline {
		return owner, nil
	}
	api := github.CLI{Host: strings.Split(base, "/")[0], Directory: checkout}
	return verifyUpgradeHead(ctx, api, base, owner)
}

func verifyUpgradeHead(ctx context.Context, api github.API, base string, owner config.UpgradeContext) (config.UpgradeContext, error) {
	pull, err := github.FetchPull(ctx, api, base, owner.PR)
	if err != nil {
		return owner, err
	}
	head := strings.ToLower(pull.Host + "/" + pull.HeadRepository)
	if _, err = tasks.RepositoryIdentity(head); err != nil || head != strings.TrimPrefix(strings.ToLower(owner.Repository), "remote:") || head != strings.TrimPrefix(strings.ToLower(owner.Origin), "remote:") {
		return owner, errors.New("upgrade requires the PR head repository checkout")
	}
	owner.HeadRepository = head
	return owner, nil
}
