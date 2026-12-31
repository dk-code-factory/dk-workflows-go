package tasks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
)

type testInstallation struct{}

func (testInstallation) IdentityDigest() string { return "test" }
func (testInstallation) GitEnvironment(ctx context.Context, remote string, write bool) ([]string, error) {
	return []string{"TEST_SCOPE=" + remote}, nil
}
func TestAppGitTransport(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := Git(t.Context(), dir, "init", "--quiet"); err != nil {
		t.Fatal(err)
	}
	s := servicepolicy.Source{Path: root + "/policy"}
	if err := os.WriteFile(s.Path, []byte(`{"version":1,"repositories":{"o/r":{"profile":"developer"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	gate, err := s.Admit("github.com/o/r", dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := gate.WithInstallation(testInstallation{}).Bind(t.Context())
	remote := "https://github.com/o/r.git"
	var env []string
	if err := installationRead(ctx, &env, dir, []string{"status"}); err != nil || env != nil {
		t.Fatal("local plumbing received credentials")
	}
	if err := installationRead(gate.Bind(ctx), &env, dir, []string{"ls-remote", "--heads", remote, "main"}); err == nil {
		t.Fatal("ambient credentials")
	}
	if err := installationRead(ctx, &env, dir, []string{"fetch", remote}); err == nil {
		t.Fatal("unknown transport")
	}
	if err := installationRead(ctx, &env, dir, []string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null", "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", remote, "refs/heads/main:refs/private/main"}); err != nil || len(env) != 1 || env[0] != "TEST_SCOPE="+remote {
		t.Fatal(err)
	}
	if _, err := Git(t.Context(), dir, "config", "--local", "credential.helper", "store"); err != nil {
		t.Fatal(err)
	}
	if err := installationGit(ctx, &env, dir, remote, true); err == nil {
		t.Fatal("unsafe transport settings")
	}
}
