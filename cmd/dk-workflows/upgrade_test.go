package main

import (
	"context"
	"errors"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type upgradeForkAPI string

func (f upgradeForkAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	if method == "GET" && body == nil {
		switch path {
		case "repos/base/r/pulls/7":
			return value.Map{"number": 7, "html_url": "https://github.com/base/r/pull/7", "user": value.Map{"id": 1}, "base": value.Map{"repo": value.Map{"full_name": "base/r"}, "ref": "main", "sha": "base"}, "head": value.Map{"repo": value.Map{"full_name": string(f)}, "ref": "topic", "sha": "head"}}, nil
		case "repos/base/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": "base"}}, nil
		}
	}
	return nil, errors.New("unexpected GitHub request")
}

func TestForkUpgradeCLIIdentity(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const pr = "https://github.com/base/r/pull/7"
	const head = "github.com/contributor/r"
	const base = "github.com/base/r"
	for _, args := range [][]string{{"init", "--quiet"}, {"remote", "add", "origin", "https://" + head + ".git"}} {
		if _, err := tasks.Git(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	owner, err := upgradeOwner(t.Context(), dir, head, "", pr)
	if err != nil || owner.Upstream != base || owner.Repository != head || owner.Origin != head {
		t.Fatal(owner, err)
	}
	got, err := verifyUpgradeHead(t.Context(), upgradeForkAPI("Contributor/r"), base, owner)
	if err != nil || got.HeadRepository != head {
		t.Fatal(got, err)
	}
	for _, source := range []string{"", "base/r", "unrelated/r"} {
		if _, err = verifyUpgradeHead(t.Context(), upgradeForkAPI(source), base, owner); err == nil {
			t.Fatal(source)
		}
	}
	if _, err = upgradeOwner(t.Context(), dir, head, "github.com/unrelated/r", pr); err == nil {
		t.Fatal("unrelated upstream accepted")
	}
	owner.Origin = base
	if _, err = verifyUpgradeHead(t.Context(), upgradeForkAPI("contributor/r"), base, owner); err == nil {
		t.Fatal("accepted base checkout")
	}
}
