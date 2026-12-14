package workflow

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func nativeAssemblyFixture(t *testing.T) (*Runtime, Request) {
	t.Helper()
	assembly := ""
	switch runtime.GOARCH {
	case "amd64":
		assembly = "#include \"textflag.h\"\n#include \"constants.h\"\nTEXT ·Answer(SB),NOSPLIT,$0-8\n MOVQ $VALUE, ret+0(FP)\n RET\n"
	case "arm64":
		assembly = "#include \"textflag.h\"\n#include \"constants.h\"\nTEXT ·Answer(SB),NOSPLIT,$0-8\n MOVD $VALUE, R0\n MOVD R0, ret+0(FP)\n RET\n"
	default:
		t.Skip("native assembly fixture covers supported amd64/arm64 release targets")
	}
	r, request := nativeValidationFixture(t, "local", map[string]string{
		"native/unused_test.go":                  "package native\nimport(_ \"missing.example/unused-dependency-test\";\"testing\")\nfunc TestUnused(t *testing.T){}\n",
		"native/answer.go":                       "package native\nfunc Answer()int\n",
		"native/answer_" + runtime.GOARCH + ".s": assembly,
		"native/constants.h":                     "#include \"include/value.h\"\n",
		"native/include/value.h":                 "#include \"include2/value.h\"\n",
		"native/include2/value.h":                "#define VALUE 1\n",
		"native/include/include2/value.h":        "#define VALUE 99\n",
		"answer_test.go":                         "package fixture\nimport(\"testing\";\"example.com/fixture/native\")\nfunc TestSelected(t *testing.T){if native.Answer()!=1{t.Fatal(\"wrong assembly answer\")}}\n",
	}, config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"})
	// A tiny real native object avoids treating .syso support as a fake path-only
	// fixture. No C source is placed in the Go package; no cgo is enabled.
	cfile := filepath.Join(t.TempDir(), "object.c")
	if err := os.WriteFile(cfile, []byte("int validation_fixture_object = 1;\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "cc", "-c", cfile, "-o", filepath.Join(r.Directory, "native", "object.syso"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("native object fixture compilation failed: %v\n%s", err, output)
	}
	return r, request
}

func TestValidationNativeAssemblyHeaderObjectFreshness(t *testing.T) {
	t.Parallel()
	r, request := nativeAssemblyFixture(t)
	tools, err := r.RepositoryTools(false, request)
	if err != nil {
		t.Fatal(err)
	}
	run := validationTool(t, tools, "run_validation")
	id := GoTestOperationID(request.ValidationProfile.TargetedTests[0])
	result, err := runValidation(run, id)
	if err != nil || value.Obj(result)["selected_test_result"] != "pass" {
		t.Fatal("normal native assembly/header/object package was withdrawn", result, err)
	}
	for _, name := range []string{"native/answer_" + runtime.GOARCH + ".s", "native/constants.h", "native/include/value.h", "native/include2/value.h", "native/object.syso"} {
		path := filepath.Join(r.Directory, name)
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, append(append([]byte{}, original...), '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = runValidation(run, id); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
			t.Fatal("changed native compilation input retained delivered permission", name, err)
		}
		if err = os.WriteFile(path, original, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "native", "include", "include2", "value.h"), []byte("#define VALUE 999\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "unrelated.txt"), []byte("unconsumed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "native", "unused_test.go"), []byte("package native\nimport(_ \"missing.example/changed-unused-import\";\"testing\")\nfunc TestUnused(t *testing.T){t.Fatal(\"unused\")}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(run, id); err != nil {
		t.Fatal("unused dependency tests/imports revoked native validation", err)
	}
	// Physical escape evidence is rejected, including native assembly previously
	// skipped by the eager .go-only scanner.
	assembly := filepath.Join(r.Directory, "native", "answer_"+runtime.GOARCH+".s")
	original, err := os.ReadFile(assembly)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.s")
	if err = os.WriteFile(outside, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(assembly); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, assembly); err != nil {
		t.Fatal(err)
	}
	if _, err = GoTestOperations(r.Directory, request.ValidationProfile.TargetedTests); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatal("active native assembly symlink escaped physical scope", err)
	}
}

func TestValidationRetainedNativeSuccessInvalidatesOnlyConsumedResources(t *testing.T) {
	t.Parallel()
	r, request := nativeAssemblyFixture(t)
	ctx := context.Background()
	if output, err := exec.CommandContext(ctx, "git", "init", r.Directory).CombinedOutput(); err != nil {
		t.Fatal(string(output), err)
	}
	r.Validation.ReuseContract = "fixture-toolchain-native-runtime-external-inputs-v1"
	id := tasks.ID()
	request.ID = id
	request.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}, Required: true}
	request.Inputs = value.Map{"operation": GoTestOperationID(request.ValidationProfile.TargetedTests[0])}
	control, err := tasks.CreateWorkflow(ctx, r.Locations, id, r.Directory)
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Config: r.Validation.Config, Lifecycle: control, ExecutionIdentity: "same-exact-validation-authority"}
	r.Engine = e
	r.Bind()
	out, err := e.Execute(ctx, request)
	if err != nil || !out.Complete {
		t.Fatal(out, err)
	}
	path := filepath.Join(control.Root, "control.json")
	before, err := storage.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	original := value.Clone(value.Obj(before["tasks"])[id])
	identity := before["identity"]
	if err = os.WriteFile(filepath.Join(r.Directory, "unrelated.txt"), []byte("not consumed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(r.Directory, "native", "unused_test.go"), []byte("package native\nimport(_ \"missing.example/changed-unused-import\";\"testing\")\nfunc TestUnused(t *testing.T){}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = control.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	out, err = e.Execute(ctx, request)
	if err != nil || !out.Complete || !out.Reused {
		t.Fatal("unchanged compilation inputs did not reuse retained native success", out, err)
	}
	for _, name := range []string{"native/answer_" + runtime.GOARCH + ".s", "native/constants.h", "native/include/value.h", "native/include2/value.h", "native/object.syso"} {
		resource := filepath.Join(r.Directory, name)
		bytes, err := os.ReadFile(resource)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(resource, append(append([]byte{}, bytes...), '\n'), 0600); err != nil {
			t.Fatal(err)
		}
		if err = control.Resume(ctx); err != nil {
			t.Fatal(err)
		}
		out, err = e.Execute(ctx, request)
		if err == nil || out.Complete || !strings.Contains(err.Error(), "needs-refresh") {
			t.Fatal("stale retained native compilation result reused", name, out, err)
		}
		after, err := storage.Read(path)
		if err != nil {
			t.Fatal(err)
		}
		if after["identity"] != identity || !value.Equal(value.Obj(after["tasks"])[id], original) {
			t.Fatal("invalidation replaced original task evidence, authority or allowances", name, before, after)
		}
		if err = os.WriteFile(resource, bytes, 0600); err != nil {
			t.Fatal(err)
		}
		if err = control.Resume(ctx); err != nil {
			t.Fatal(err)
		}
		out, err = e.Execute(ctx, request)
		if err != nil || !out.Complete || !out.Reused {
			t.Fatal("restored original resources did not reuse original evidence", name, out, err)
		}
	}
}

func TestValidationHistoricalSuccessRequiresExplicitKnownReuseInputs(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing contract", "unknown checkout", "ignored input"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r, request := nativeValidationFixture(t, "ci", map[string]string{
				"answer.go":      "package fixture\n",
				"answer_test.go": "package fixture\nimport(\"testing\";\"os\")\nfunc TestSelected(t *testing.T){f,e:=os.OpenFile(\"executions\",os.O_CREATE|os.O_APPEND|os.O_WRONLY,0600);if e!=nil{t.Fatal(e)};defer f.Close();if _,e=f.WriteString(\"run\\n\");e!=nil{t.Fatal(e)}}\n",
			}, config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"})
			ctx := context.Background()
			r.Validation.ReuseContract = "fixture-external-runtime-inputs-v1"
			if mode != "unknown checkout" {
				if output, err := exec.CommandContext(ctx, "git", "init", r.Directory).CombinedOutput(); err != nil {
					t.Fatal(string(output), err)
				}
			}
			if mode == "missing contract" {
				r.Validation.ReuseContract = ""
			}
			if mode == "ignored input" {
				if err := os.WriteFile(filepath.Join(r.Directory, ".gitignore"), []byte("private.conf\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(r.Directory, "private.conf"), []byte("uncaptured secret input"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			request.ID = tasks.ID()
			request.Invocation = config.Invocation{Skill: config.ValidationSkill, Options: value.Map{}, Required: true}
			request.Inputs = value.Map{"operation": GoTestOperationID(request.ValidationProfile.TargetedTests[0])}
			control, err := tasks.CreateWorkflow(ctx, r.Locations, request.ID, r.Directory)
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{Config: r.Validation.Config, Lifecycle: control, ExecutionIdentity: "immutable-original-controls-and-contract"}
			r.Engine = e
			r.Bind()
			out, err := e.Execute(ctx, request)
			if err != nil || !out.Complete || out.Reused {
				t.Fatal("fresh targeted execution required a reuse grant", out, err)
			}
			path := filepath.Join(control.Root, "control.json")
			before, err := storage.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			original := value.Clone(value.Obj(before["tasks"])[request.ID])
			if err = control.Resume(ctx); err != nil {
				t.Fatal(err)
			}
			out, err = e.Execute(ctx, request)
			if err == nil || out.Complete || out.Reused || !strings.Contains(err.Error(), "not eligible for reuse") {
				t.Fatal("unknown execution inputs authorized reuse", out, err)
			}
			after, err := storage.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			if after["identity"] != before["identity"] || !value.Equal(value.Obj(after["tasks"])[request.ID], original) {
				t.Fatal("disabled reuse replaced original outcome, authority or allowances", before, after)
			}
			executions, err := os.ReadFile(filepath.Join(r.Directory, "executions"))
			if err != nil || string(executions) != "run\n" {
				t.Fatal("historical success was replayed", string(executions), err)
			}
		})
	}
}
