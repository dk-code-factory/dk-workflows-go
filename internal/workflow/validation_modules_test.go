package workflow

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestValidationCachedThirdPartyInputsStayPrivateAndFresh(t *testing.T) {
	// Keep serial: dependency fixtures change process-wide GOMODCACHE for runtime admission and execution.
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			// Keep serial: each profile installs a different process-wide GOMODCACHE.
			r, request := nativeValidationFixture(t, location, map[string]string{"answer.go": "package fixture\n", "answer_test.go": "package fixture\nimport(\"testing\";\"os\";\"example.com/dependency\")\nfunc TestSelected(t *testing.T){if dependency.Answer()!=\"one\"{t.Fatal(\"dependency changed\")};if e:=os.WriteFile(\"selected-ran\",[]byte(\"compiled external dependency\"),0600);e!=nil{t.Fatal(e)}}\nfunc TestExcluded(t *testing.T){t.Fatal(\"broad escape\")}\n"}, config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"})
			module := seedCachedGoDependency(t, r.Directory)
			tools, err := r.RepositoryTools(false, request)
			if err != nil {
				t.Fatal(err)
			}
			run := validationTool(t, tools, "run_validation")
			id := GoTestOperationID(request.ValidationProfile.TargetedTests[0])
			if _, err = runValidation(run, id); err != nil {
				t.Fatal("ordinary third-party compilation rejected", err)
			}
			if bytes, err := os.ReadFile(filepath.Join(r.Directory, "selected-ran")); err != nil || string(bytes) != "compiled external dependency" {
				t.Fatal("selected native dependency never ran", string(bytes), err)
			}
			// Dependency tests and their unavailable imports are outside the compiler graph.
			unused := filepath.Join(module, "unused_test.go")
			if err = os.Chmod(unused, 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(unused, []byte("package dependency\nimport(_ \"missing.example/different-unused-test\";\"testing\")\nfunc TestUnused(t *testing.T){}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = runValidation(run, id); err != nil {
				t.Fatal("unused foreign dependency test revoked native admission", err)
			}
			// Foreign resources are not exposed as source-file read capabilities.
			reader := validationTool(t, tools, "read_file")
			if _, err = reader.Execute(context.Background(), json.RawMessage(`{"path":"`+filepath.ToSlash(filepath.Join(module, "answer.go"))+`"}`)); err == nil {
				t.Fatal("module cache became worker read scope")
			}
			ctx := context.Background()
			if output, err := exec.CommandContext(ctx, "git", "init", r.Directory).CombinedOutput(); err != nil {
				t.Fatal(string(output), err)
			}
			r.Validation.ReuseContract = "fixture-toolchain-external-inputs-v1"
			request.ID = tasks.ID()
			request.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}, Required: true}
			request.Inputs = value.Map{"operation": id}
			control, err := tasks.CreateWorkflow(ctx, r.Locations, request.ID, r.Directory)
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{Config: r.Validation.Config, Lifecycle: control, ExecutionIdentity: "original-external-input-contract"}
			r.Engine = e
			r.Bind()
			if out, err := e.Execute(ctx, request); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			statePath := filepath.Join(control.Root, "control.json")
			original, err := storage.Read(statePath)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"answer.go", "answer.txt", "go.mod", "cached declaration"} {
				path := filepath.Join(module, name)
				if name == "cached declaration" {
					path = filepath.Join(os.Getenv("GOMODCACHE"), "cache", "download", "example.com", "dependency", "@v", "v1.0.0.mod")
				}
				bytes, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err = os.Chmod(path, 0600); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, append(append([]byte{}, bytes...), '\n'), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err = runValidation(run, id); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
					t.Fatal("changed foreign compiler input dispatched", name, err)
				}
				if err = control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				if out, err := e.Execute(ctx, request); err == nil || out.Reused || (name != "cached declaration" && !strings.Contains(err.Error(), "needs-refresh")) {
					t.Fatal("foreign changed retained success reused", name, out, err)
				}
				after, err := storage.Read(statePath)
				if err != nil || !value.Equal(value.Obj(after["tasks"])[request.ID], value.Obj(original["tasks"])[request.ID]) || original["identity"] != after["identity"] {
					t.Fatal("invalidation changed original outcome or allowances", after, err)
				}
				if err = os.WriteFile(path, bytes, 0600); err != nil {
					t.Fatal(err)
				}
				if err = control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				if out, err := e.Execute(ctx, request); err != nil || !out.Reused || !out.Complete {
					t.Fatal("restored dependency not reusable under original contract", name, out, err)
				}
			}
			if err = os.Chmod(module, 0700); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "outside.txt")
			if err = os.WriteFile(outside, []byte("one"), 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(filepath.Join(module, "answer.txt")); err != nil {
				t.Fatal(err)
			}
			if err = os.Symlink(outside, filepath.Join(module, "answer.txt")); err != nil {
				t.Fatal(err)
			}
			if _, err = GoTestOperations(r.Directory, request.ValidationProfile.TargetedTests); err == nil {
				t.Fatal("foreign embedded input symlink admitted")
			}
			if err = os.Remove(filepath.Join(module, "answer.txt")); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(module, "answer.txt"), []byte("one"), 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(filepath.Join(module, "answer.go")); err != nil {
				t.Fatal(err)
			}
			if _, err = GoTestOperations(r.Directory, request.ValidationProfile.TargetedTests); err == nil {
				t.Fatal("unavailable dependency established admission")
			}
		})
	}
}

// seedCachedGoDependency constructs a task-private file proxy, then uses Go's
// offline module download to establish the real cache layout and go.sum entries.
// It never writes a shared module cache or accesses the network.
func seedCachedGoDependency(t *testing.T, checkout string) string {
	return seedCachedGoDependencyKind(t, checkout, false)
}

func seedCachedGoDependencyKind(t *testing.T, checkout string, legacy bool) string {
	t.Helper()
	cache, proxy := t.TempDir(), t.TempDir()
	t.Setenv("GOMODCACHE", cache)
	const module = "example.com/dependency"
	const version = "v1.0.0"
	mod := "module " + module + "\n\ngo 1.22\n"
	if legacy {
		mod = "module " + module + "\n"
	}
	files := map[string]string{"go.mod": mod, "answer.go": "package dependency\nimport _ \"embed\"\n//go:embed answer.txt\nvar answer string\nfunc Answer()string{return answer}\n", "answer.txt": "one", "unused_test.go": "package dependency\nimport(_ \"missing.example/unused-tests\";\"testing\")\nfunc TestUnused(t *testing.T){t.Fatal(\"must not run\")}\n"}
	if legacy {
		delete(files, "go.mod")
	}
	versionDir := filepath.Join(proxy, module, "@v")
	if err := os.MkdirAll(versionDir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{version + ".mod": mod, version + ".info": `{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`, "list": version + "\n"} {
		if err := os.WriteFile(filepath.Join(versionDir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	zipFile, err := os.Create(filepath.Join(versionDir, version+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(zipFile)
	for name, body := range files {
		entry, err := archive.Create(module + "@" + version + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(entry, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipFile.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checkout, "go.mod"), []byte("module example.com/fixture\n\ngo 1.22\n\nrequire "+module+" "+version+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "mod", "download", module+"@"+version)
	command.Dir = checkout
	command.Env = append(os.Environ(), "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "GOSUMDB=off", "GOPROXY="+(&url.URL{Scheme: "file", Path: proxy}).String())
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatal("private offline module fixture", string(output), err)
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(cache, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(path, 0700)
			}
			return nil
		})
	})
	return filepath.Join(cache, module+"@"+version)
}

func TestValidationRepositoryCachedDependenciesExecuteThroughRuntimeTools(t *testing.T) {
	t.Parallel()
	directory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	directory = filepath.Dir(filepath.Dir(directory))
	selected := config.GoTestSelection{Path: "internal/config/validation_test.go", Name: "TestValidationRejectsMalformedAndUnsupportedPolicy"}
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	options := &config.ValidationOptions{BroadLocation: "ci", TargetedTests: []config.GoTestSelection{selected}}
	profile, err := loader.Validation("", "", options)
	if err != nil {
		t.Fatal(err)
	}
	r := Runtime{Directory: directory, Validation: &ValidationBroker{Config: loader, Directory: directory, GoTests: true}}
	tools, err := r.RepositoryTools(false, Request{ID: "offline-own-dependency-regression", Role: "implementation", Validation: options, ValidationProfile: &profile})
	if err != nil {
		t.Fatal(err)
	}
	result, err := runValidation(validationTool(t, tools, "run_validation"), GoTestOperationID(selected))
	if err != nil || value.Obj(result)["selected_test_result"] != "pass" {
		t.Fatal("repository SDK/jsonschema compilation not supported", result, err)
	}
}

func TestValidationLegacyCachedModuleWithoutExtractedDeclaration(t *testing.T) {
	// Keep serial: dependency fixtures change process-wide GOMODCACHE for runtime admission and execution.
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			// Keep serial: each profile installs a different process-wide GOMODCACHE.
			selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
			r, request := nativeValidationFixture(t, location, map[string]string{"answer.go": "package fixture\n", "answer_test.go": "package fixture\nimport(\"testing\";\"os\";\"example.com/dependency\")\nfunc TestSelected(t *testing.T){if dependency.Answer()!=\"one\"{t.Fatal(\"legacy dependency changed\")};if e:=os.WriteFile(\"legacy-ran\",[]byte(\"native compiled legacy cache\"),0600);e!=nil{t.Fatal(e)}}\n"}, selected)
			module := seedCachedGoDependencyKind(t, r.Directory, true)
			if _, err := os.Lstat(filepath.Join(module, "go.mod")); !os.IsNotExist(err) {
				t.Fatal("legacy archive contains extracted declaration", err)
			}
			ctx := context.Background()
			tools, err := r.RepositoryToolsContext(ctx, false, request)
			if err != nil {
				t.Fatal(err)
			}
			run := validationTool(t, tools, "run_validation")
			id := GoTestOperationID(selected)
			result, err := runValidation(run, id)
			if err != nil || value.Obj(result)["selected_test_result"] != "pass" {
				t.Fatal("legacy cached module not compiled", result, err)
			}
			if bytes, err := os.ReadFile(filepath.Join(r.Directory, "legacy-ran")); err != nil || string(bytes) != "native compiled legacy cache" {
				t.Fatal("no actual legacy native execution", string(bytes), err)
			}
			if output, err := tasks.Git(ctx, r.Directory, "init"); err != nil {
				t.Fatal(string(output), err)
			}
			r.Validation.ReuseContract = "fixture-legacy-native-toolchain-and-external-inputs-v1"
			request.ID = tasks.ID()
			request.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}, Required: true}
			request.Inputs = value.Map{"operation": id}
			control, err := tasks.CreateWorkflow(ctx, r.Locations, request.ID, r.Directory)
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{Config: r.Validation.Config, Lifecycle: control, ExecutionIdentity: "immutable-original-legacy-validation-controls"}
			r.Engine = e
			r.Bind()
			if out, err := e.Execute(ctx, request); err != nil || !out.Complete {
				t.Fatal(out, err)
			}
			statePath := filepath.Join(control.Root, "control.json")
			original, err := storage.Read(statePath)
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range []string{"source", "cached declaration", "created extracted declaration"} {
				path := filepath.Join(module, "answer.go")
				if kind == "cached declaration" {
					path = filepath.Join(os.Getenv("GOMODCACHE"), "cache", "download", "example.com", "dependency", "@v", "v1.0.0.mod")
				}
				if kind == "created extracted declaration" {
					path = filepath.Join(module, "go.mod")
					if err = os.Chmod(module, 0700); err != nil {
						t.Fatal(err)
					}
				}
				bytes, readErr := os.ReadFile(path)
				if kind != "created extracted declaration" && readErr != nil {
					t.Fatal(readErr)
				}
				if kind != "created extracted declaration" {
					if err = os.Chmod(path, 0600); err != nil {
						t.Fatal(err)
					}
				}
				changed := append(append([]byte{}, bytes...), '\n')
				if kind == "created extracted declaration" {
					changed = []byte("module example.com/dependency\n")
				}
				if err = os.WriteFile(path, changed, 0600); err != nil {
					t.Fatal(err)
				}
				if _, err = runValidation(run, id); err == nil {
					t.Fatal("legacy input mutation retained delivered admission", kind)
				}
				if err = control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				if out, err := e.Execute(ctx, request); err == nil || out.Reused {
					t.Fatal("legacy changed input reused retained success", kind, out, err)
				}
				after, err := storage.Read(statePath)
				if err != nil || original["identity"] != after["identity"] || !value.Equal(value.Obj(original["tasks"])[request.ID], value.Obj(after["tasks"])[request.ID]) {
					t.Fatal("legacy invalidation replaced original identity/evidence/allowances", after, err)
				}
				if kind == "created extracted declaration" {
					err = os.Remove(path)
				} else {
					err = os.WriteFile(path, bytes, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
				if err = control.Resume(ctx); err != nil {
					t.Fatal(err)
				}
				if out, err := e.Execute(ctx, request); err != nil || !out.Complete || !out.Reused {
					t.Fatal("restored legacy evidence not reusable", kind, out, err)
				}
			}
		})
	}
}
