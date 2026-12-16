package tasks

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestInitialBranchPushExactLeaseAndNativeProof(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	remote := filepath.Join(t.TempDir(), "remote.git")
	git := func(args ...string) string {
		raw, err := Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "--quiet")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "base")
	base := git("rev-parse", "HEAD")
	git("clone", "--quiet", "--bare", dir, remote)
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "first code")
	first := git("rev-parse", "HEAD")
	ref := "refs/heads/initial"
	url := "file://" + remote
	receipt, err := ControllerCreateBranch(ctx, dir, url, first, ref)
	if err != nil || !ControllerPushApplied(receipt, dir, url, first, ref, "") {
		t.Fatal(receipt, err)
	}
	original := value.Clone(receipt)
	for _, mutation := range []string{"version", "raw", "partial", "argv"} {
		t.Run(mutation, func(t *testing.T) {
			changed := value.Clone(receipt).(value.Map)
			switch mutation {
			case "version":
				changed["controller_push_version"] = 2
			case "raw":
				changed["output_base64"] = ""
			case "partial":
				delete(changed, "output_sha256")
			case "argv":
				changed["argv"] = []any{"push", "--force"}
			}
			if ControllerPushApplied(changed, dir, url, first, ref, "") {
				t.Fatal("changed native proof accepted")
			}
		})
	}
	rejected, err := ControllerCreateBranch(ctx, dir, url, base, ref)
	if err == nil || !ControllerPushRejected(rejected, dir, url, base, ref, "") {
		t.Fatal("absent-ref lease overwrote existing branch", rejected, err)
	}
	if got := git("ls-remote", "--heads", url, ref); !strings.HasPrefix(got, first+"\t") {
		t.Fatal(got)
	}
	if result, err := ControllerPush(ctx, dir, url, base, ref, first); err == nil || result != nil {
		t.Fatal("ancestry check allowed replacement", result, err)
	}
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "second code")
	next := git("rev-parse", "HEAD")
	if _, err = Git(ctx, remote, "update-ref", "-d", ref, first); err != nil {
		t.Fatal(err)
	}
	rejected, err = ControllerPush(ctx, dir, url, next, ref, first)
	if err == nil || !ControllerPushRejected(rejected, dir, url, next, ref, first) || git("ls-remote", "--heads", url, ref) != "" {
		t.Fatal("deleted branch implicitly recreated", rejected, err)
	}
	if !value.Equal(receipt, original) {
		t.Fatal("original native receipt changed")
	}
}
