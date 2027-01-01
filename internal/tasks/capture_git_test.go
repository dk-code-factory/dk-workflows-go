package tasks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCaptureGitPins(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			dir := t.TempDir()
			git := func(args ...string) string {
				t.Helper()
				raw, err := Git(ctx, dir, args...)
				if err != nil {
					t.Fatal(args, err)
				}
				return strings.TrimSpace(string(raw))
			}
			git("init", "-q", "--object-format="+format)
			commit := func(message string) string {
				git("-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", message, "--no-gpg-sign", "--allow-empty")
				return git("rev-parse", "HEAD")
			}
			base := commit("base")
			path := filepath.Join(dir, "sample.bin")
			if err := os.WriteFile(path, []byte{0, 1, 2, 255}, 0600); err != nil {
				t.Fatal(err)
			}
			git("add", "sample.bin")
			head := commit("binary")
			_, spec, _ := testStore(t)
			spec["inputs"] = value.Map{"git": path}
			pins := value.Map{"checkout": dir, "head": head, "target": base, "base": base, "history": true, "head_sensitive": true}
			spec["git"] = pins
			capture := func() Capture {
				t.Helper()
				c, err := CaptureSpec(ctx, spec)
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			fixed := capture()
			inputs := value.Obj(value.Obj(fixed.Components["inputs"])["git"])
			if value.Obj(inputs["resource"])["sha256"] != value.Hash([]byte{0, 1, 2, 255}) || inputs["diff_sha256"] == value.Hash(nil) || !value.Text(inputs["history"]) || value.Obj(inputs["trees"])["head"] != git("rev-parse", "HEAD^{tree}") {
				t.Fatal(inputs)
			}
			pins["head"] = "HEAD"
			if symbolic := capture(); symbolic.Fingerprint != fixed.Fingerprint || !value.Equal(symbolic.Provenance, fixed.Provenance) {
				t.Fatal("symbolic capture differs")
			}
			next := commit("same tree")
			advanced := capture()
			if value.Obj(advanced.Provenance["commits"])["head"] != next || advanced.Fingerprint == fixed.Fingerprint {
				t.Fatal("stale symbolic pin")
			}
			pins["head"] = head
			if capture().Fingerprint != fixed.Fingerprint {
				t.Fatal("immutable capture changed")
			}
			pins["history"], pins["head_sensitive"] = false, false
			insensitive := capture()
			pins["head"] = next
			if capture().Fingerprint != insensitive.Fingerprint {
				t.Fatal("same tree lost reuse")
			}
			pins["head"] = strings.Repeat("a", len(head))
			if _, err := CaptureSpec(ctx, spec); err == nil {
				t.Fatal("missing object accepted")
			}
		})
	}
}
