package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Use preprovisioned image digests. These tests never pull images or install
// toolchains and each operation still runs through the service sandbox.
func TestDockerJavaCompile(t *testing.T) {
	t.Parallel()
	image := os.Getenv("DK_TEST_JAVA_IMAGE")
	if image == "" {
		t.Skip("requires a pinned Maven and JDK 17 fixture image")
	}
	pom, err := os.ReadFile("testdata/containers/java/pom.xml")
	if err != nil {
		t.Fatal(err)
	}
	ctx, dir := profileFixture(t, javaProfile(), map[string]string{
		"pom.xml":                   string(pom),
		"src/main/java/Client.java": "public record Client(String name) {}\n",
		"src/test/java/Usage.java":  "class Usage { Client client = new Client(\"fixture\"); }\n",
	}, image, false)
	runFixtureRecipe(t, ctx, dir, "java-17-compile", "BUILD SUCCESS")
}

func TestDockerNodeBuild(t *testing.T) {
	t.Parallel()
	image := os.Getenv("DK_TEST_NODE_IMAGE")
	if image == "" {
		t.Skip("requires a pinned Node 24 and npm 11.19.1 fixture image")
	}
	ctx, dir := profileFixture(t, javascriptProfile(), map[string]string{
		"package.json":      `{"name":"fixture","version":"1.0.0","scripts":{"build":"node build.cjs"}}`,
		"package-lock.json": `{"name":"fixture","version":"1.0.0","lockfileVersion":3,"packages":{"":{"name":"fixture","version":"1.0.0"}}}`,
		"build.cjs": `require("node:fs").writeFileSync("result.js","module.exports = 42")
if (require("./result.js") !== 42) throw Error("invalid module")
console.log("module verified")
`,
	}, image, false)
	runFixtureRecipe(t, ctx, dir, "node-24-build", "module verified")
}

func TestDockerPythonCompile(t *testing.T) {
	t.Parallel()
	image := os.Getenv("DK_TEST_PYTHON_IMAGE")
	if image == "" {
		t.Skip("requires a pinned Python 3.11 and uv fixture image")
	}
	ctx, dir := profileFixture(t, pythonProfile(), map[string]string{
		"pyproject.toml":       "[project]\nname = 'fixture'\nversion = '0.1.0'\nrequires-python = '>=3.11'\n",
		"alternator/client.py": "def answer():\n    return 42\n",
		"tests/test_client.py": "from alternator.client import answer\nassert answer() == 42\n",
		"examples/demo.py":     "from alternator.client import answer\nprint(answer())\n",
	}, image, false)
	const id = "python-3.11-compile"
	runFixtureRecipe(t, ctx, dir, id, "")
	// compileall is quiet on success. Confirm it visits the source tree.
	if err := os.WriteFile(filepath.Join(dir, "alternator", "client.py"), []byte("def broken(:\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ops, err := projectOperations(ctx, dir, storage.Locations{}, id)
	if err != nil || len(ops) != 1 {
		t.Fatal(ops, err)
	}
	result, err := ops[0].Execute(ctx)
	if err == nil || value.Int(result["exit_status"]) == 0 || !strings.Contains(value.String(result["output"]), "SyntaxError") {
		t.Fatal(result, err)
	}
}
