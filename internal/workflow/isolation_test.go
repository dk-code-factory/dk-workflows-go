package workflow

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
)

const isolationFixtureImage = "docker.io/library/golang@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0"

func isolatedFixture(t *testing.T, mode, image string, extra ...string) (context.Context, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Git(t.Context(), dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	source := servicepolicy.Source{Path: t.TempDir() + "/policy"}
	field := ""
	if image != "" {
		field = fmt.Sprintf(`,"image":%q`, image)
	}
	if err := os.WriteFile(source.Path, []byte(fmt.Sprintf(`{"version":1,"repositories":{"o/r":{"profile":"developer","validation":{"mode":%q%s}}}}`, mode, field+strings.Join(extra, ""))), 0600); err != nil {
		t.Fatal(err)
	}
	gate, err := source.Admit("github.com/o/r", dir)
	if err != nil {
		t.Fatal(err)
	}
	return gate.Bind(t.Context()), dir
}

func TestIsolatedValidationBoundary(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ci", "ci_only", "isolated", "isolated_and_ci"} {
		image := isolationFixtureImage
		if strings.HasPrefix(mode, "isolated") {
			image = ""
		}
		ctx, dir := isolatedFixture(t, mode, image)
		for _, id := range []string{"go-build", "cargo-suite"} {
			result, err := runProjectProcess(ctx, dir, projectCommand{recipe: id}, nil, nil, io.Discard, io.Discard)
			if err == nil || result.Started {
				t.Fatal("host fallback", mode, id)
			}
		}
	}
	for _, mode := range []string{"isolated", "isolated_and_ci"} {
		ctx, dir := isolatedFixture(t, mode, isolationFixtureImage)
		tool, err := projectCommandIdentity(ctx, projectCommand{recipe: "go-build"})
		if err != nil || tool["image"] != isolationFixtureImage {
			t.Fatal(tool, err)
		}
		if err = os.WriteFile(dir+"/go.mod", []byte("module fixture\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = isolatedArchive(ctx, dir); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(dir+"/.env", nil, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = isolatedArchive(ctx, dir); err == nil {
			t.Fatal("included private input")
		}
	}
	args := containerArgs("fixture", isolationFixtureImage, "go", []string{"build"}, "", "", false, "")
	for _, flag := range []string{"--read-only", "--network=none", "--cpus=2", "--memory=2g", "--pids-limit=256", "--cap-drop=ALL", "--pull=never", "--rm", "115s"} {
		if !slices.Contains(args, flag) {
			t.Fatal(flag)
		}
	}
}

func TestDockerValidation(t *testing.T) {
	t.Parallel()
	if os.Getenv("DK_TEST_DOCKER") != "1" {
		t.Skip("requires local pinned Linux toolchain")
	}
	ctx, dir := isolatedFixture(t, "isolated_and_ci", isolationFixtureImage)
	for name, body := range map[string]string{
		"go.mod": "module example.org/fixture\n\ngo 1.24\n",
		"check_test.go": `package fixture
import ("os";"testing")
func TestIsolation(t *testing.T){
 if os.Getuid()!=65534{t.Fatal("unexpected uid")}
 for _,key:=range []string{"GH_TOKEN","GITHUB_TOKEN","OPENAI_API_KEY","DK_TEST_DOCKER"}{if _,ok:=os.LookupEnv(key);ok{t.Fatal(key)}}
 for _,path:=range []string{".git","/var/run/docker.sock"}{if _,err:=os.Stat(path);!os.IsNotExist(err){t.Fatal(path)}}
 if err:=os.WriteFile("change",nil,0600);err!=nil{t.Fatal(err)}
}
func TestOther(t *testing.T){t.Fatal("wrong selection")}
`} {
		if err := os.WriteFile(dir+"/"+name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ops, err := goTestOperations(ctx, dir, []config.GoTestSelection{{Path: "check_test.go", Name: "TestIsolation"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ops[0].Execute(t.Context()); err == nil {
		t.Fatal("lost validation gate")
	}
	result, err := ops[0].Execute(ctx)
	if err != nil || result["selected_test_result"] != "pass" {
		t.Fatal(err, result["stderr"], result["output"])
	}
	if _, err = os.Stat(dir + "/change"); !os.IsNotExist(err) {
		t.Fatal("container wrote to checkout")
	}
}
