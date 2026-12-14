package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestValidationProductionSDKToolsRunVerifiedSelectedGoTest(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	files := map[string]string{"go.mod": "module fixture\n\ngo 1.22\n", "answer.go": "package fixture\nfunc Answer() int{return 1}\n", "answer_test.go": `package fixture
import("testing";"os")
func TestSelected(t *testing.T){if Answer()!=1{t.Fatal("wrong answer")};if err:=os.WriteFile("sdk-selected-ran",[]byte("native selected test"),0600);err!=nil{t.Fatal(err)}}
func TestExcluded(t *testing.T){t.Fatal("broad suite escaped")}
`}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	options := &config.ValidationOptions{BroadLocation: "ci", TargetedTests: []config.GoTestSelection{selected}}
	profile, err := loader.Validation("", "", options)
	if err != nil {
		t.Fatal(err)
	}
	request := Request{ID: "implementation", Role: "implementation", Validation: options, ValidationProfile: &profile}
	runtime := Runtime{Directory: directory, Validation: &ValidationBroker{Config: loader, Directory: directory, GoTests: true}}
	worker := SDKWorker{Config: loader, Directory: directory, ToolsContext: func(ctx context.Context, r Request) ([]agents.Tool, error) {
		return runtime.RepositoryToolsContext(ctx, false, r)
	}}
	cfg, _, err := worker.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	tool := validationTool(t, cfg.Tools, "run_validation")
	result, err := runValidation(tool, GoTestOperationID(selected))
	if err != nil || value.Obj(result)["selected_test_result"] != "pass" {
		t.Fatal(result, err)
	}
	if b, err := os.ReadFile(filepath.Join(directory, "sdk-selected-ran")); err != nil || string(b) != "native selected test" {
		t.Fatal(string(b), err)
	}
	// The exact AST and compilation scope are rechecked before another dispatch.
	if err = os.WriteFile(filepath.Join(directory, "answer.go"), []byte("package fixture\nfunc Answer()int{return 2}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(tool, GoTestOperationID(selected)); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
		t.Fatal("changed compilation input retained execution permission", err)
	}
}

func TestValidationGoSelectionsRejectUnknownFunctionsAndEscapes(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	for name, body := range map[string]string{"go.mod": "module fixture\n\ngo 1.22\n", "test_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, selected := range []config.GoTestSelection{{Path: "test_test.go", Name: "Test.*"}, {Path: "../test_test.go", Name: "TestSelected"}, {Path: "test_test.go", Name: "-args"}} {
		if _, err := GoTestOperations(directory, []config.GoTestSelection{selected}); err == nil {
			t.Fatal("invalid selection admitted", selected)
		}
	}
	operations, err := GoTestOperations(directory, []config.GoTestSelection{{Path: "test_test.go", Name: "TestSelected"}})
	if err != nil || len(operations) != 1 {
		t.Fatal("valid-package control rejected", operations, err)
	}
	if _, err := GoTestOperations(directory, []config.GoTestSelection{{Path: "test_test.go", Name: "TestUnknown"}}); err == nil || !strings.Contains(err.Error(), "uniquely identify one active file/function") {
		t.Fatal("unknown function check not reached", err)
	}
	if err := os.Symlink(filepath.Join(directory, "test_test.go"), filepath.Join(directory, "alias_test.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := GoTestOperations(directory, []config.GoTestSelection{{Path: "alias_test.go", Name: "TestSelected"}}); err == nil {
		t.Fatal("symlink selection admitted")
	}
}

func TestValidationGoMalformedTestSignature(t *testing.T) {
	t.Parallel()
	r, _ := nativeValidationFixture(t, "ci", map[string]string{"test_test.go": "package fixture\nfunc TestFake(){}\n"}, config.GoTestSelection{Path: "test_test.go", Name: "TestFake"})
	if _, err := GoTestOperations(r.Directory, []config.GoTestSelection{{Path: "test_test.go", Name: "TestFake"}}); err == nil || !strings.Contains(err.Error(), "wrong signature") {
		t.Fatal("malformed signature admitted", err)
	}
}

func TestValidationGoReplacementBlocksRejectUnusedDirectives(t *testing.T) {
	t.Parallel()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()
			r, request := nativeValidationFixture(t, location, map[string]string{
				"go.mod":         "module \"example.com/fixture\" // module identity\n\ngo 1.22\n// replace( is only a comment\n",
				"answer_test.go": "package fixture\nimport(\"testing\";\"os\")\nfunc TestSelected(t *testing.T){if err:=os.WriteFile(\"selected-ran\",[]byte(\"pass\"),0600);err!=nil{t.Fatal(err)}}\n",
			}, selected)
			tools, err := r.RepositoryToolsContext(context.Background(), false, request)
			if err != nil {
				t.Fatal("quoted module/comment control rejected", err)
			}
			if result, err := runValidation(validationTool(t, tools, "run_validation"), GoTestOperationID(selected)); err != nil || value.Obj(result)["selected_test_result"] != "pass" {
				t.Fatal("quoted module/comment did not execute", result, err)
			}
			if err := os.Remove(filepath.Join(r.Directory, "selected-ran")); err != nil {
				t.Fatal(err)
			}
			mod := "module \"example.com/fixture\" // module identity\n\ngo 1.22\nreplace(\n example.com/unused v1.0.0 => example.com/elsewhere v1.0.0\n)\n"
			if err := os.WriteFile(filepath.Join(r.Directory, "go.mod"), []byte(mod), 0600); err != nil {
				t.Fatal(err)
			}
			// Prove this is a valid, unused directive accepted by the native
			// parser, rather than an unrelated malformed-module rejection.
			if packages, err := readGoPackages(context.Background(), r.Directory, selected, goValidationEnvironment()); err != nil || len(packages) == 0 {
				t.Fatal("no-space unused block is not a valid native module control", err)
			}
			if _, err := GoTestOperations(r.Directory, []config.GoTestSelection{selected}); err == nil || !strings.Contains(err.Error(), "module replacements require") {
				t.Fatal("valid unused no-space replacement block admitted", err)
			}
			if _, err := os.Stat(filepath.Join(r.Directory, "selected-ran")); !os.IsNotExist(err) {
				t.Fatal("rejected replacement executed selected body", err)
			}
		})
	}
}
