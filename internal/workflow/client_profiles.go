package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
)

// Client recipes belong to one exact service repository. A manifest can
// invalidate an adapter but cannot register an executable or arguments.
type clientRecipe struct {
	id              string
	kind            ValidationKind
	tool            string
	args            []string
	runtime, target string
}
type clientProfile struct {
	repository string
	required   []string
	recipes    []clientRecipe
	ci         []string
}

const clients = "github.com/scylladb/alternator-client-"
const goClient = clients + "golang"

func goWorkspaceProfile() clientProfile {
	targets := []string{"./shared/...", "./sdkv1/...", "./sdkv2/..."}
	return clientProfile{goClient, []string{"go.work", "shared/go.mod", "sdkv1/go.mod", "sdkv2/go.mod", "Makefile", ".github/workflows/tests.yml"}, []clientRecipe{
		{"go-build", BroadBuild, "go", append([]string{"build", "-mod=readonly", "-p=1"}, targets...), "", ""},
		{"go-suite", BroadSuite, "go", append([]string{"test", "-json", "-count=1", "-cover", "-race", "-mod=readonly", "-p=1"}, targets...), "", ""},
		{"go-format", BroadFormatter, "gofmt", []string{"-l", "shared", "sdkv1", "sdkv2"}, "", ""},
		{"go-lint", BroadLinter, "golangci-lint", append([]string{"run", "--config", ".golangci.yml"}, targets...), "", ""},
	}, []string{"tests.yml: make build", "tests.yml: make check", "tests.yml: make test-unit", "tests.yml: make test-integration", "tests.yml: make test-release-signing"}}
}

func clientProfiles() []clientProfile {
	return []clientProfile{goWorkspaceProfile(), javaProfile(), javascriptProfile(), pythonProfile(), rustProfile(), cppProfile(), dotnetProfile()}
}

func clientFor(ctx context.Context, dir string) (*clientProfile, error) {
	gate, ok := servicepolicy.Bound(ctx)
	if !ok {
		return nil, nil
	}
	for _, p := range clientProfiles() {
		if p.repository != gate.Repository() {
			continue
		}
		policy, err := gate.Current()
		if err != nil {
			return nil, err
		}
		for _, rel := range p.required {
			path := filepath.Join(dir, rel)
			info, err := os.Lstat(path)
			actual, e := filepath.EvalSymlinks(path)
			if err != nil || e != nil || actual != path || !info.Mode().IsRegular() {
				return nil, errors.New("client validation profile needs refresh: " + rel)
			}
		}
		if p.repository == goClient {
			data, err := regularGoInput(dir, "go.work")
			if err != nil {
				return nil, err
			}
			fields := strings.Fields(string(data))
			if len(fields) != 8 || fields[0] != "go" || !slices.Equal(fields[2:], []string{"use", "(", "./sdkv1", "./sdkv2", "./shared", ")"}) {
				return nil, errors.New("unexpected Go workspace layout")
			}
		}
		if p.repository == clients+"csharp" {
			if err := selectFrameworks(dir, &p); err != nil {
				return nil, err
			}
		}
		p.recipes = slices.DeleteFunc(p.recipes, func(r clientRecipe) bool {
			if r.runtime == "cpp-integration" && !policy.Scylla {
				return true
			}
			if r.target == "" {
				return false
			}
			info, err := os.Lstat(filepath.Join(dir, r.target))
			return err != nil || !info.Mode().IsRegular()
		})
		return &p, nil
	}
	return nil, nil
}
func isGoWorkspace(ctx context.Context) bool {
	gate, ok := servicepolicy.Bound(ctx)
	return ok && gate.Repository() == goClient
}

func goWorkspaceModule(s string) bool { return s == "shared" || s == "sdkv1" || s == "sdkv2" }

func defaultSuites(ctx context.Context, dir string) ([]string, error) {
	p, err := clientFor(ctx, dir)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return []string{"go-suite"}, nil
	}
	var ids []string
	for _, recipe := range p.recipes {
		if recipe.kind == BroadSuite {
			ids = append(ids, recipe.id)
		}
	}
	if len(ids) == 0 {
		return nil, errors.New("no client suite registered")
	}
	return ids, nil
}
