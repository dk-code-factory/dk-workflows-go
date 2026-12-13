package github

import (
	"context"
	"testing"
)

func TestRemoteIdentitiesAndPRContext(t *testing.T) {
	t.Parallel()
	for _, remote := range []string{"git@GitHub.com:Owner/Repo.git", "https://github.com/Owner/Repo.git", "ssh://git@github.com/Owner/Repo"} {
		id, err := RemoteIdentity(remote)
		if err != nil || id != "github.com/owner/repo" {
			t.Fatal(id, err)
		}
	}
	for _, remote := range []string{"https://github.com/o/../r", "https://github.com/o/r?token=secret", "/local/repo", "https://github.com:443/o/r"} {
		if _, err := RemoteIdentity(remote); err == nil {
			t.Fatal("accepted noncanonical remote")
		}
	}
	repo, _, err := RepositoryContext(context.Background(), t.TempDir(), "", "https://github.com/o/r/pull/1", "")
	if err != nil || repo != "github.com/o/r" {
		t.Fatal(repo, err)
	}
	if _, _, err = RepositoryContext(context.Background(), t.TempDir(), "github.com/other/r", "https://github.com/o/r/pull/1", ""); err == nil {
		t.Fatal("explicit subject mismatch accepted")
	}
}
