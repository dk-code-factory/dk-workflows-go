package gitstate

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDescriptionEvidence(t *testing.T) {
	t.Parallel()
	dir, git, write := inspectionFixture(t)
	write("PULL_REQUEST_TEMPLATE.md", "Original")
	write("custom.md", "Selected")
	git("add", ".")
	git("commit", "--no-gpg-sign", "-qm", "target")
	target := git("rev-parse", "HEAD")
	write("PULL_REQUEST_TEMPLATE.md", "Changed")
	git("commit", "--no-gpg-sign", "-qam", "head")
	write("custom.md", "Uncommitted")
	for name, want := range map[string]string{"": "Original", "custom.md": "Selected"} {
		evidence, err := DescriptionEvidence(t.Context(), dir, target, "HEAD", name)
		if err != nil || value.Obj(evidence["template"])["body"] != want || !strings.Contains(value.String(evidence["diff"]), "+Changed") {
			t.Fatal(evidence, err)
		}
	}
	for _, name := range []string{"missing", "/etc/passwd", "../custom.md", "*.md"} {
		if _, err := DescriptionEvidence(t.Context(), dir, target, "HEAD", name); err == nil {
			t.Fatal(name)
		}
	}
}
