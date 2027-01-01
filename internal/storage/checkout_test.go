package storage

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCheckoutBoundaries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(b))
		}
	}
	git("init", "-q")
	git("-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "--no-gpg-sign", "--allow-empty", "-qm", "base")
	linked := filepath.Join(t.TempDir(), "linked")
	git("worktree", "add", "--detach", linked)
	nested := filepath.Join(linked, "sub")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(linked, "config"), filepath.Join(root, ".git", "private")} {
		if _, err := PrivateRoot(path, ""); err == nil {
			t.Fatal("unrelated root", path)
		}
		if err := OutsideCheckout(path, nested); err == nil {
			t.Fatal(path)
		}
	}
	if err := OutsideCheckout(filepath.Join(t.TempDir(), "private"), nested); err != nil {
		t.Fatal(err)
	}
	bare := t.TempDir()
	git("init", "--bare", bare)
	if _, err := PrivateRoot(filepath.Join(bare, "objects", "data"), ""); err == nil {
		t.Fatal("unrelated bare repository")
	}
	if err := OutsideCheckout(filepath.Join(bare, "config"), filepath.Join(bare, "objects")); err == nil {
		t.Fatal("bare repository")
	}
}
