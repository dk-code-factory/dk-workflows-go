package gitstate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestIssueTemplateAtCommit(t *testing.T) {
	t.Parallel()
	dir, git, write := inspectionFixture(t)
	if err := os.MkdirAll(filepath.Join(dir, ".github", "ISSUE_TEMPLATE"), 0755); err != nil {
		t.Fatal(err)
	}
	const path = ".github/ISSUE_TEMPLATE/bug.yml"
	write(".github/ISSUE_TEMPLATE/config.yml", "disable blank")
	write(path, "name: Bug")
	git("add", ".")
	git("commit", "-qm", "bug")
	write(path, "uncommitted")
	check := func(name string) {
		evidence, err := IssueTemplate(t.Context(), dir, name)
		if err != nil || value.Obj(evidence["template"])["body"] != "name: Bug" {
			t.Fatal(evidence, err)
		}
	}
	check("")
	write(".github/ISSUE_TEMPLATE/feature.md", "## Feature")
	git("add", ".github/ISSUE_TEMPLATE/feature.md")
	git("commit", "-qm", "feature")
	check(path)
	for _, bad := range []string{"", "../outside", "missing", "/abs"} {
		if _, err := IssueTemplate(t.Context(), dir, bad); err == nil {
			t.Fatal(bad)
		}
	}
}
