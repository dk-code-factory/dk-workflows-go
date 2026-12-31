package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestUpgradeLegacyDomainReceipts(t *testing.T) {
	t.Parallel()
	for _, domain := range []string{"rules", "drafting", "completion", "commit-policy", "pr-size", "ci-exceptions"} {
		t.Run(domain, func(t *testing.T) {
			u := upgradeFixture(t)
			if domain == "pr-size" {
				u.Repository = "path:" + u.Checkout
				u.Origin = u.Repository
			}
			root, _ := u.Locations.Path("tasks")
			dir := filepath.Join(root, "configuration-history")
			id := "cfg-abcdef0123456789abcdef0123456789"
			path := filepath.Join(dir, id+".json")
			receipt := value.Map{}
			d := value.Map{"id": "earlier", "operation": 0, "path": []any{"setting"}, "after": value.Map{"present": false}}
			row := value.Map{"id": id, "context": value.Map{"repository": "github.com/unrelated/old", "checkout": "/removed/checkout"}, "status": "applied", "ask": "Keep earlier choice", "operations": []any{value.Map{"domain": domain, "scope": "repo"}}, "decisions": []any{d}, "progress": []any{value.Map{"receipt": receipt}}}
			if err := storage.Atomic(dir+".lock", nil); err != nil {
				t.Fatal(err)
			}
			save := func() {
				t.Helper()
				if err := storage.Write(path, row); err != nil {
					t.Fatal(err)
				}
			}
			save()
			if _, err := u.run(t.Context(), value.Map{"action": "upgrade-start"}); err == nil || !strings.Contains(err.Error(), "readback receipt") {
				t.Fatal(err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
				t.Fatal(files, err)
			}
			original, _ := u.domainPath(domain, u.Repository)
			receipt["path"] = filepath.Join("/previous-machine/private-data", filepath.Base(filepath.Dir(original)), filepath.Base(original))
			save()
			before, _ := os.ReadFile(path)
			a, err := u.PrepareOptions("test", "new ask", u.Repository, "dk-workflows:dk-ci", value.Map{"timeout_seconds": 41})
			if err != nil {
				t.Fatal(err)
			}
			preview, err := u.ReviewContext(a, u.Repository, "")
			if err != nil || len(value.List(preview["candidates"])) != 1 {
				t.Fatal(preview, err)
			}
			claim := reserveTranslation(t, u)
			review := translationProposal(t, u, claim, []any{})
			if len(value.List(review["lineage"])) != 1 {
				t.Fatal(review)
			}
			upgradeCall(t, u, "upgrade-prepare", review)
			upgradeCall(t, u, "upgrade-apply", claim)
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
				t.Fatal("history changed", err)
			}
		})
	}
}
