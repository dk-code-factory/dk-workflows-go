package configlayout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestLayoutConsumerReceipts(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	const repo = "github.com/fork/r"
	const pr = "https://github.com/base/r/pull/7"
	check := func(ok bool, scopes []string) {
		t.Helper()
		release, err := acquire(t.Context(), loc, false, 2, scopes)
		if err == nil {
			release()
		}
		if ok != (err == nil) {
			t.Fatal(scopes, err)
		}
	}
	check(false, Scopes(repo, ""))
	if entries, err := os.ReadDir(loc.Home); err != nil || len(entries) > 0 {
		t.Fatal("read created history", entries, err)
	}
	root, _ := loc.Path("tasks")
	dir := filepath.Join(root, "configuration-history")
	if err := storage.Atomic(dir+".lock", nil); err != nil {
		t.Fatal(err)
	}
	id := "cfg-" + strings.Repeat("a", 32)
	path := filepath.Join(dir, id+".json")
	write := func(scopes ...string) {
		t.Helper()
		if err := storage.Write(path, value.Map{"id": id, "context": value.Map{"repository": repo}, "layout_revision": 2, "status": "applied", "upgrade": value.Map{"scopes": scopes}}); err != nil {
			t.Fatal(err)
		}
	}
	write("user", "repo:"+repo)
	check(true, Scopes("remote:"+repo, "", "workflow"))
	check(false, Scopes("github.com/other/r", ""))
	for _, domain := range []string{"completion", "rules", "drafting", "commit-policy", "pr-size", "ci-exceptions", "pr-partition"} {
		check(false, Scopes(repo, pr, domain))
	}
	write("user", "repo:"+repo, "domain:"+repo, "ci:github.com/base/r", "pr:"+pr)
	check(true, Scopes(repo, pr, "completion", "pr-partition", "rules"))
	check(false, Scopes(repo, pr, "ci-exceptions"))
	check(false, Scopes(repo, pr+"1", "pr-partition"))
	write("user", "repo:"+repo, "ci:"+repo)
	check(true, Scopes(repo, "", "ci-exceptions"))
	check(false, Scopes(repo, "", "completion"))
	if unlock, err := acquire(t.Context(), loc, true, 2, Scopes(repo, "", "completion")); err == nil {
		unlock()
		t.Fatal("write acquired an unupgraded scope")
	}
	if unlock, err := acquire(t.Context(), loc, true, 2, Scopes(repo, "", "ci-exceptions")); err != nil {
		t.Fatal(err)
	} else {
		unlock()
	}
}
