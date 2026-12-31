package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

func clientFixture(t *testing.T, p clientProfile, files map[string]string) (context.Context, string) {
	t.Helper()
	return profileFixture(t, p, files, isolationFixtureImage, false)
}
func profileFixture(t *testing.T, p clientProfile, files map[string]string, image string, scylla bool) (context.Context, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(t.Context(), dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	for _, name := range p.required {
		if _, ok := files[name]; !ok {
			files[name] = ""
		}
	}
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	policyDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := servicepolicy.Source{Path: policyDir + "/policy"}
	policy := fmt.Sprintf(`{"version":1,"repositories":{%q:{"profile":"developer","validation":{"image":%q,"scylla":%t}}}}`, strings.TrimPrefix(p.repository, "github.com/"), image, scylla)
	if err = os.WriteFile(source.Path, []byte(policy), 0600); err != nil {
		t.Fatal(err)
	}
	gate, err := source.Admit(p.repository, dir)
	if err != nil {
		t.Fatal(err)
	}
	return gate.Bind(t.Context()), dir
}

func workspaceFixture(t *testing.T) (context.Context, string) {
	t.Helper()
	files := map[string]string{"go.work": "go 1.26.0\n\nuse (\n\t./sdkv1\n\t./sdkv2\n\t./shared\n)\n"}
	for _, m := range []string{"shared", "sdkv1", "sdkv2"} {
		files[m+"/go.mod"] = "module " + goClient + "/" + m + "\n\ngo 1.26.0\n"
		files[m+"/example.go"] = "package example\n\nconst Value = 1\n"
		files[m+"/example_test.go"] = `package example
import "testing"
func TestValue(t *testing.T){if Value!=1{t.Fatal(Value)}}
`
	}
	files["sdkv2/example.go"] = "package example\nimport common \"" + goClient + "/shared\"\nconst Value=common.Value\n"
	return clientFixture(t, goWorkspaceProfile(), files)
}

func TestGoWorkspaceCatalog(t *testing.T) {
	t.Parallel()
	ctx, dir := workspaceFixture(t)
	ids, err := projectRecipeIDs(ctx, dir)
	if err != nil || !slices.Equal(ids, []string{"go-build", "go-suite", "go-format", "go-lint"}) {
		t.Fatal(ids, err)
	}
	if ids, err = projectRecipeIDs(t.Context(), dir); err != nil || len(ids) != 0 {
		t.Fatal(ids, err)
	}
	ops, err := projectOperations(ctx, dir, storage.Locations{})
	if err != nil || len(ops) != 4 {
		t.Fatal(ops, err)
	}
	for _, op := range ops {
		if _, err := projectProcessCommand(t.Context(), *op.command); err == nil {
			t.Fatal("host admission")
		}
		_, args, err := op.command.arguments()
		if err != nil {
			t.Fatal(err)
		}
		for _, module := range []string{"shared", "sdkv1", "sdkv2"} {
			if !slices.Contains(args, "./"+module+"/...") && !slices.Contains(args, module) {
				t.Fatal(op.ID, args)
			}
		}
		if op.ID == "go-suite" && !slices.Contains(args, "-race") {
			t.Fatal(args)
		}
	}
	if err = os.Remove(dir + "/sdkv1/go.mod"); err != nil {
		t.Fatal(err)
	}
	if _, err = projectRecipeIDs(ctx, dir); err == nil {
		t.Fatal("missing module")
	}
}

func TestDockerGoWorkspace(t *testing.T) {
	t.Parallel()
	if os.Getenv("DK_TEST_DOCKER") != "1" {
		t.Skip("requires pinned Go image")
	}
	ctx, dir := workspaceFixture(t)
	ops, err := goTestOperations(ctx, dir, []config.GoTestSelection{{Path: "sdkv2/example_test.go", Name: "TestValue"}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := ops[0].Execute(ctx)
	if err != nil || result["selected_test_result"] != "pass" {
		t.Fatal(err, result["stderr"], result["output"])
	}
	broad, err := projectOperations(ctx, dir, storage.Locations{}, "go-suite")
	if err != nil || len(broad) != 1 {
		t.Fatal(err)
	}
	result, err = broad[0].Execute(ctx)
	if err != nil {
		t.Fatal(err, result["stderr"])
	}
	for _, module := range []string{"shared", "sdkv1", "sdkv2"} {
		if !strings.Contains(fmt.Sprint(result["output"]), goClient+"/"+module) {
			t.Fatal(module, result["output"])
		}
	}
}
