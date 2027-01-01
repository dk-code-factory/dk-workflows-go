package workflow

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

func TestClientRegressionEvidence(t *testing.T) {
	t.Parallel()
	cases := []struct{ client, name, example string }{
		{"golang", "shared/query_plan_unit_test.go", "func TestPlan(t *testing.T) {}"},
		{"java", "src/test/java/com/scylladb/alternator/LazyQueryPlanTest.java", "  @Test\n void testPlan(){}"},
		{"javascript", "test/query-plan.test.ts", "  it('selects nodes', () => {});"},
		{"python", "tests/unit/test_query_plan.py", "    def test_plan(self): pass"},
		{"python", "native/tests/conversion.rs", "#[test]\nfn conversion() {}"},
		{"rust", "tests/discovery_shutdown.rs", "#[tokio::test(start_paused = true)]"},
		{"cpp", "tests/query_plan_test.cpp", "TEST(Plan, Nodes) {}"},
		{"csharp", "UnitTests/KeyRoutingUnitTests.cs", " [TestCase(1)]"},
	}
	ctx := t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if _, err := tasks.Git(ctx, dir, args...); err != nil {
			t.Fatal(args, err)
		}
	}
	write := func(name, body string) {
		t.Helper()
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	for _, name := range []string{"mode_test.go", "deleted_test.go", "changed_test.go"} {
		write(name, "func TestOriginal(t *testing.T) {}")
	}
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=t@example.org", "commit", "--no-gpg-sign", "-qm", "base")
	if err := os.Remove(filepath.Join(dir, "deleted_test.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "mode_test.go"), 0755); err != nil {
		t.Fatal(err)
	}
	write("changed_test.go", "func TestUpdated(t *testing.T) {}")
	write("README.md", "func TestDocs(t *testing.T) {}")
	write("empty_test.go", "// func TestComment(t *testing.T) {}")
	write("foreign_test.go", "func TestOther(t *testing.T) {}")
	for _, c := range cases {
		body := c.example
		if root := os.Getenv("DK_CLIENT_FIXTURES"); root != "" {
			raw, err := os.ReadFile(filepath.Join(root, c.client, c.name))
			if err != nil {
				t.Fatal(err)
			}
			body = string(raw)
		}
		write(c.name, body)
	}
	before, err := gitstate.InspectWorkspace(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		r := Runtime{Repository: clients + c.client, Directory: dir}
		paths := []string{"README.md", "empty_test.go", "mode_test.go", "deleted_test.go", c.name}
		got, err := r.regressionCandidates(ctx, before, paths)
		if err != nil || !slices.Equal(got, []string{c.name}) {
			t.Fatal(c.name, got, err)
		}
	}
	r := Runtime{Repository: goClient, Directory: dir}
	got, err := r.regressionCandidates(ctx, before, []string{"changed_test.go"})
	if err != nil || !slices.Equal(got, []string{"changed_test.go"}) {
		t.Fatal(got, err)
	}
	write("changed_test.go", "func TestLater(t *testing.T) {}")
	if _, err := r.regressionCandidates(ctx, before, []string{"changed_test.go"}); err == nil {
		t.Fatal("accepted changed source")
	}
}
