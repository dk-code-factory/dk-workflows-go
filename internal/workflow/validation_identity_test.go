package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func nativeValidationFixture(t *testing.T, location string, files map[string]string, selection config.GoTestSelection) (*Runtime, Request) {
	t.Helper()
	directory := t.TempDir()
	if _, ok := files["go.mod"]; !ok {
		files["go.mod"] = "module example.com/fixture // module identity\n\ngo 1.22\n"
	}
	for name, body := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(directory, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	options := &config.ValidationOptions{BroadLocation: location, TargetedTests: []config.GoTestSelection{selection}}
	profile, err := loader.Validation("", "", options)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{Directory: directory, Locations: loader.Locations, Validation: &ValidationBroker{Config: loader, Directory: directory, GoTests: true}}
	return r, Request{ID: "same-request", Role: "implementation", Validation: options, ValidationProfile: &profile}
}

func TestValidationActiveFileIdentityAndSkippedTests(t *testing.T) {
	t.Parallel()
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()
			selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
			r, request := nativeValidationFixture(t, location, map[string]string{
				"answer.go": "package fixture\n",
				"answer_test.go": `package fixture
import("testing";"os")
func TestSelected(t *testing.T){_ = os.WriteFile("internal-ran",[]byte("run"),0600);t.Skip("selected skip")}
`,
				"external_test.go": `package fixture_test
import("testing";"os")
func TestSelected(t *testing.T){_ = os.WriteFile("external-ran",[]byte("unselected"),0600)}
`,
			}, selected)
			tools, err := r.RepositoryTools(false, request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = runValidation(validationTool(t, tools, "run_validation"), GoTestOperationID(selected)); err == nil {
				t.Fatal("ambiguous internal/external test identity ran")
			}
			for _, marker := range []string{"internal-ran", "external-ran"} {
				if _, err = os.Stat(filepath.Join(r.Directory, marker)); !os.IsNotExist(err) {
					t.Fatal("unselected or ambiguous body executed", marker, err)
				}
			}
			if err = os.WriteFile(filepath.Join(r.Directory, "external_test.go"), []byte("package fixture_test\nimport \"testing\"\nfunc TestOther(t *testing.T){}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = validationTool(t, tools, "refresh_validation").Execute(context.Background(), json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
			result, err := runValidation(validationTool(t, tools, "run_validation"), GoTestOperationID(selected))
			if err == nil || value.Obj(result)["selected_test_result"] != "skip" {
				t.Fatal("selected skip established success", result, err)
			}
			if _, err = os.Stat(filepath.Join(r.Directory, "external-ran")); !os.IsNotExist(err) {
				t.Fatal("excluded external body ran", err)
			}
			suffix := "windows"
			if runtime.GOOS == "windows" {
				suffix = "linux"
			}
			excluded := config.GoTestSelection{Path: "answer_" + suffix + "_test.go", Name: "TestSelected"}
			r, request = nativeValidationFixture(t, location, map[string]string{
				"answer.go": "package fixture\n",
				excluded.Path: `package fixture
import("testing";"os")
func TestSelected(t *testing.T){_ = os.WriteFile("excluded-ran",[]byte("must not run"),0600)}
`,
				"answer_active_test.go": `package fixture
import("testing";"os")
func TestSelected(t *testing.T){_ = os.WriteFile("wrong-active-ran",[]byte("must not run"),0600)}
`,
			}, excluded)
			tools, err = r.RepositoryTools(false, request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = runValidation(validationTool(t, tools, "run_validation"), GoTestOperationID(excluded)); err == nil {
				t.Fatal("excluded selected file substituted another active function")
			}
			for _, marker := range []string{"excluded-ran", "wrong-active-ran"} {
				if _, err = os.Stat(filepath.Join(r.Directory, marker)); !os.IsNotExist(err) {
					t.Fatal("build-excluded selection executed another body", marker, err)
				}
			}
		})
	}
}

func TestValidationEventFailuresCannotBeOverwritten(t *testing.T) {
	t.Parallel()
	for _, events := range [][]string{{"run", "skip", "run", "pass"}, {"run", "fail", "pass"}, {"run", "pass", "run", "pass"}, {"pass", "run"}} {
		output := &testOutput{name: "TestSelected"}
		for _, action := range events {
			raw, _ := json.Marshal(value.Map{"Action": action, "Test": "TestSelected"})
			_, _ = output.Write(append(raw, '\n'))
		}
		if output.runs == 1 && !output.invalid && output.terminal == "pass" {
			t.Fatal("invalid/repeated/skipped/failed event sequence established success", events)
		}
	}
}

func TestValidationSyntaxRepairRefreshKeepsOriginalSDKAuthority(t *testing.T) {
	t.Parallel()
	selected := config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"}
	r, request := nativeValidationFixture(t, "local", map[string]string{"answer.go": "package fixture\nfunc Answer() int{return 1\n", "answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){if Answer()!=1{t.Fatal(\"wrong answer\")}}\n"}, selected)
	original := value.MustDigest(request)
	worker := SDKWorker{Config: r.Validation.Config, Directory: r.Directory, ToolsContext: func(ctx context.Context, request Request) ([]agents.Tool, error) {
		return r.RepositoryToolsContext(ctx, true, request)
	}}
	cfg, _, err := worker.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal("syntax failure withheld independently authorized SDK source tools", err)
	}
	read := validationTool(t, cfg.Tools, "read_file")
	write := validationTool(t, cfg.Tools, "write_file")
	run := validationTool(t, cfg.Tools, "run_validation")
	if _, err = runValidation(run, GoTestOperationID(selected)); err == nil {
		t.Fatal("broken syntax established validation success")
	}
	snapshot, err := read.Execute(context.Background(), json.RawMessage(`{"path":"answer.go"}`))
	if err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(value.Map{"path": "answer.go", "content": "package fixture\nfunc Answer()int{return 1}\n", "expected_sha256": value.Obj(snapshot)["sha256"]})
	if _, err = write.Execute(context.Background(), args); err != nil {
		t.Fatal("authorized source repair failed", err)
	}
	if _, err = runValidation(run, GoTestOperationID(selected)); err == nil {
		t.Fatal("old delivered evidence silently accepted repaired bytes")
	}
	if _, err = validationTool(t, cfg.Tools, "refresh_validation").Execute(context.Background(), json.RawMessage(`{}`)); err != nil {
		t.Fatal("same-authority refresh failed", err)
	}
	result, err := runValidation(run, GoTestOperationID(selected))
	if err != nil || value.Obj(result)["selected_test_result"] != "pass" {
		t.Fatal(result, err)
	}
	if original != value.MustDigest(request) || request.ID != "same-request" || request.ValidationProfile.Provenance != "invocation" {
		t.Fatal("refresh changed accepted request, selection or policy authority")
	}
	if !strings.Contains(value.String(value.Obj(result)["output"]), "TestSelected") {
		t.Fatal("no actual selected execution evidence", result)
	}
}
