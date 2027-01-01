package clients

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCapabilityMatrix(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	git := func(args ...string) {
		if _, err := tasks.Git(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	for file, text := range map[string]string{"client.go": "package example\n// key affinity and retries", "client_test.go": "package example\n// retry", "README.md": "gzip and retries"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("-c", "user.name=fixture", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false", "commit", "-m", "base")
	if err := os.WriteFile(filepath.Join(dir, "client.go"), []byte("gzip"), 0600); err != nil {
		t.Fatal(err)
	}
	c := Catalog()[0]
	row, err := Inspect(t.Context(), c, dir)
	if err != nil {
		t.Fatal(err)
	}
	evidence := value.Obj(row["evidence"])
	retry := value.Obj(evidence["retries"])
	if len(retry) != 3 || value.Int(value.Obj(retry["source"])["line"]) != 2 || value.Obj(evidence["compression"])["source"] != nil {
		t.Fatal(evidence)
	}
	input := value.Map{c.Repository(): row}
	result := Compare(input)
	if len(value.Obj(result["clients"])) != 7 || len(value.Obj(result["topics"])) != 11 || Compare(input)["digest"] != result["digest"] {
		t.Fatal(result)
	}
	cells := value.Obj(value.Obj(result["topics"])["compression"])
	if value.Obj(cells[c.Repository()])["state"] != "unknown" || value.Obj(cells[Catalog()[1].Repository()])["state"] != "unavailable" {
		t.Fatal(cells)
	}
}
func TestPinnedClients(t *testing.T) {
	t.Parallel()
	root := os.Getenv("DK_CLIENT_FIXTURES")
	if root == "" {
		t.Skip("optional pinned checkouts")
	}
	for _, c := range Catalog() {
		row, err := Inspect(t.Context(), c, filepath.Join(root, c.Language))
		if err != nil || row["revision"] != c.Revision {
			t.Fatal(c.Language, err)
		}
		counts := map[string]int{}
		for _, raw := range value.Obj(row["evidence"]) {
			for kind := range value.Obj(raw) {
				counts[kind]++
			}
		}
		t.Log(c.Language, row["files"], counts)
		if counts["source"] == 0 || counts["tests"] == 0 || counts["docs"] == 0 {
			t.Fatal("missing evidence")
		}
	}
}
