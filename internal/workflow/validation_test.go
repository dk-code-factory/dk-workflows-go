package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/policies"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func validationFixture(t *testing.T, location string) (*ValidationBroker, Request, *int) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "regression_test.go"), []byte("selected regression test"), 0600); err != nil {
		t.Fatal(err)
	}
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	own := &config.ValidationOptions{BroadLocation: location}
	profile, err := loader.Validation("fixture.invalid/owner/repo", "", own)
	if err != nil {
		t.Fatal(err)
	}
	calls := new(int)
	b := &ValidationBroker{Config: loader, Repository: "fixture.invalid/owner/repo", Directory: dir}
	for _, kind := range []ValidationKind{TargetedTest, BroadBuild, BroadSuite, BroadFormatter, BroadLinter} {
		op := ValidationOperation{ID: string(kind), Revision: "fixture-v1", Kind: kind, Effect: ValidationReadOnly, Paths: []string{"regression_test.go"}, Execute: func(context.Context) (value.Map, error) {
			*calls++
			return value.Map{"selected_test_and_necessary_compilation": true}, nil
		}}
		if kind == TargetedTest {
			op.Tests = []SelectedTest{{Path: "regression_test.go", Name: "TestRegression"}}
		}
		b.Operations = append(b.Operations, op)
	}
	return b, Request{ID: "fix", Role: "implementation", Validation: own, ValidationProfile: &profile}, calls
}
func validationTool(t *testing.T, tools []agents.Tool, name string) agents.Tool {
	t.Helper()
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("missing tool %s", name)
	return agents.Tool{}
}
func runValidation(tool agents.Tool, id string) (any, error) {
	return tool.Execute(context.Background(), json.RawMessage(`{"operation":"`+id+`"}`))
}

func TestValidationBrokerCIAndLocalAdmissionAndRouting(t *testing.T) {
	t.Parallel()
	for _, location := range []string{"ci", "local"} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()
			b, request, calls := validationFixture(t, location)
			runtime := Runtime{Directory: b.Directory, Validation: b}
			tools, err := runtime.RepositoryTools(false, request)
			if err != nil {
				t.Fatal(err)
			}
			tool := validationTool(t, tools, "run_validation")
			for _, kind := range []ValidationKind{TargetedTest, BroadBuild, BroadSuite, BroadFormatter, BroadLinter} {
				result, err := runValidation(tool, string(kind))
				allowed := kind == TargetedTest || location == "local"
				if allowed && (err != nil || value.Obj(result)["selected_test_and_necessary_compilation"] != true) {
					t.Fatalf("allowed %s failed: %v %v", kind, result, err)
				}
				if !allowed && err == nil {
					t.Fatalf("CI admitted %s", kind)
				}
			}
			want := 1
			if location == "local" {
				want = 5
			}
			if *calls != want {
				t.Fatalf("executed denied work: %d", *calls)
			}
			for _, phase := range []string{"implementation", "repair", "targeted_test", "broad_validation"} {
				route, err := ValidationRoute(request.ValidationProfile, phase)
				want := "local"
				if phase == "broad_validation" {
					want = location
				}
				if err != nil || route != want {
					t.Fatal(phase, route, err)
				}
			}
			if _, err := tool.Execute(context.Background(), json.RawMessage(`{"operation":"broad_suite","kind":"targeted_test"}`)); err == nil {
				t.Fatal("model supplied a classification")
			}
			if _, err := runValidation(tool, "go test ./..."); err == nil {
				t.Fatal("model supplied a command")
			}
			if *calls != want {
				t.Fatal("invalid tool request reached executor")
			}
		})
	}
}

func TestValidationBrokerPolicyAndScopedSourceFreshness(t *testing.T) {
	t.Parallel()
	b, request, calls := validationFixture(t, "local")
	tools, err := b.Tools(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	tool := validationTool(t, tools, "run_validation")
	path, _ := b.Config.ScopePath("fixture.invalid/owner/repo")
	if err = storage.Write(path, value.Map{"extensions": value.Map{"unrelated": true}}); err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(tool, string(BroadSuite)); err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(path, value.Map{"validation": value.Map{"constraints": []any{"no_local_broad"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(tool, string(BroadSuite)); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
		t.Fatal("changed policy admitted broad execution", err)
	}
	if _, err = runValidation(tool, string(TargetedTest)); err != nil {
		t.Fatal("broad policy revoked targeted test", err)
	}
	if err = os.WriteFile(filepath.Join(b.Directory, "other.go"), []byte("unrelated source"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(tool, string(TargetedTest)); err != nil {
		t.Fatal("unrelated source revoked selected test", err)
	}
	if err = os.WriteFile(filepath.Join(b.Directory, "regression_test.go"), []byte("changed regression"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = runValidation(tool, string(TargetedTest)); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
		t.Fatal("changed selected-test evidence executed", err)
	}
	if *calls != 3 {
		t.Fatal("denied operation executed", *calls)
	}
}

func TestValidationBrokerSourcedConstraintsAndMalformedRecipes(t *testing.T) {
	t.Parallel()
	b, request, calls := validationFixture(t, "local")
	path, _ := b.Config.ScopePath("")
	if err := storage.Write(path, value.Map{"validation": value.Map{"constraints": []any{"no_local_broad"}}}); err != nil {
		t.Fatal(err)
	}
	p, err := b.Config.Validation("fixture.invalid/owner/repo", "", request.Validation)
	if err != nil {
		t.Fatal(err)
	}
	request.ValidationProfile = &p
	tools, err := b.Tools(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	tool := validationTool(t, tools, "run_validation")
	if _, err = runValidation(tool, string(BroadBuild)); err == nil {
		t.Fatal("invocation erased user constraint")
	}
	if _, err = runValidation(tool, string(TargetedTest)); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Fatal(*calls)
	}
	// A delivered local broad capability remains local when caller objects
	// change together to CI; without either snapshot clone this fails.
	b2, authority, _ := validationFixture(t, "local")
	delivered, err := b2.Tools(context.Background(), authority)
	if err != nil {
		t.Fatal(err)
	}
	authority.ValidationProfile.BroadLocation = "ci"
	authority.Validation.BroadLocation = "ci"
	if _, err = runValidation(validationTool(t, delivered, "run_validation"), string(BroadSuite)); err != nil {
		t.Fatal("caller mutation changed delivered authority", err)
	}

	b, request, _ = validationFixture(t, "local")
	for _, mutate := range []func(*ValidationOperation){func(op *ValidationOperation) { op.Tests = nil },
		func(op *ValidationOperation) { op.Effect = "" }, func(op *ValidationOperation) { op.Tests[0].Name = ".*" }, func(op *ValidationOperation) { op.Paths = []string{"missing_test.go"} }, func(op *ValidationOperation) { op.Kind = "targeted_build" }, func(op *ValidationOperation) { op.Paths = []string{"../outside"} }} {
		op := b.Operations[0]
		op.Tests = append([]SelectedTest{}, op.Tests...)
		mutate(&op)
		copy := *b
		copy.Operations = []ValidationOperation{op}
		if _, err = copy.Tools(context.Background(), request); err == nil {
			t.Fatalf("invalid recipe admitted: %#v", op)
		}
	}
}

func TestValidationBrokerRecipeChangesRevokeOnlyAffectedOperation(t *testing.T) {
	t.Parallel()
	b, request, calls := validationFixture(t, "local")
	tools, err := b.Tools(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	tool := validationTool(t, tools, "run_validation")
	b.Operations[1].Revision = "fixture-v2"
	if _, err = runValidation(tool, string(BroadBuild)); err == nil || !strings.Contains(err.Error(), "needs-refresh") {
		t.Fatal("changed recipe retained permission", err)
	}
	if _, err = runValidation(tool, string(TargetedTest)); err != nil {
		t.Fatal("unrelated recipe revoked targeted test", err)
	}
	b.Operations[0].Tests[0].Name = "TestDifferent"
	if _, err = runValidation(tool, string(TargetedTest)); err == nil {
		t.Fatal("changed selection retained permission")
	}
	if *calls != 1 {
		t.Fatal("stale recipe executed", *calls)
	}
}

func TestValidationBrokerRejectsUnknownProfileAndUnscopedEvidence(t *testing.T) {
	t.Parallel()
	b, request, calls := validationFixture(t, "local")
	request.ValidationProfile.Version = 2
	if _, err := b.Tools(context.Background(), request); err == nil {
		t.Fatal("unsupported profile admitted")
	}
	b, request, calls = validationFixture(t, "local")
	paths := []string{"other.go"}
	request.Binding = &StageBinding{Paths: &paths}
	if _, err := b.Tools(context.Background(), request); err == nil {
		t.Fatal("out-of-scope recipe admitted")
	}
	request.Binding = nil
	request.sourceFiles = map[string]bool{"other.go": true}
	if _, err := b.Tools(context.Background(), request); err == nil {
		t.Fatal("recipe escaped exact captured tool allowlist")
	}
	if *calls != 0 {
		t.Fatal(*calls)
	}
}

func TestValidationSDKBoundaryUsesControllerToolsAndDeniesNativeApproval(t *testing.T) {
	t.Parallel()
	b, request, calls := validationFixture(t, "ci")
	runtime := Runtime{Directory: b.Directory, Validation: b}
	worker := SDKWorker{Config: b.Config, Directory: b.Directory, Repository: b.Repository, Tools: func(r Request) ([]agents.Tool, error) { return runtime.RepositoryTools(false, r) }}
	cfg, prompt, err := worker.Prepare(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, `"broad_location":"ci"`) {
		t.Fatal("selected profile did not reach assigned native worker", prompt)
	}
	thread := value.Obj(cfg.Native["thread"])
	if value.Obj(thread["config"])["features.shell_tool"] != false || thread["approvalPolicy"] != "never" {
		t.Fatal("native executable tools were enabled", thread)
	}
	result, err := runValidation(validationTool(t, cfg.Tools, "run_validation"), string(TargetedTest))
	if err != nil || value.Obj(result)["selected_test_and_necessary_compilation"] != true || *calls != 1 {
		t.Fatal(result, err, *calls)
	}
	if _, err = runValidation(validationTool(t, cfg.Tools, "run_validation"), string(BroadSuite)); err == nil || *calls != 1 {
		t.Fatal("SDK tools admitted broad CI-mode validation", err, *calls)
	}
	decision, err := cfg.OnApproval(context.Background(), agents.ApprovalRequest{})
	if err != nil || decision != agents.Deny {
		t.Fatal(decision, err)
	}
}

func TestValidationControllerPropagatesProfileThroughPlanAndFinalizers(t *testing.T) {
	t.Parallel()
	_, authority, _ := validationFixture(t, "ci")
	request := scheduledRequest()
	request.Validation = authority.Validation
	request.ValidationProfile = authority.ValidationProfile
	calls := 0
	e := reviewerEngine(t, workerFunc(func(_ context.Context, child Request) (Outcome, error) {
		calls++
		if !value.Equal(child.Validation, authority.Validation) || !value.Equal(child.ValidationProfile, authority.ValidationProfile) {
			t.Fatal("child lost accepted validation authority", child.ID)
		}
		return Outcome{Complete: true, Report: value.Map{"findings": []any{}}}, nil
	}))
	out, err := e.Execute(context.Background(), request)
	if err != nil || !out.Complete || calls != 10 {
		t.Fatal(out, err, calls)
	}
}

func TestValidationSourceEffectsRequireWriteAndPreservePostRace(t *testing.T) {
	t.Parallel()
	for _, event := range []string{"readonly", "permission", "post-permission", "partial-permission", "partial-head", "no-effect-permission", "allowed"} {
		t.Run(event, func(t *testing.T) {
			t.Parallel()
			b, request, _ := validationFixture(t, "local")
			f := &externalFixture{}
			r := externalRuntime(t, f)
			r.Directory = b.Directory
			b.Repository = r.Repository
			profile, err := b.Config.Validation(b.Repository, "", request.Validation)
			if err != nil {
				t.Fatal(err)
			}
			request.ValidationProfile = &profile
			r.Validation = b
			request, err = r.RefreshStageContext(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			changed := filepath.Join(b.Directory, "regression_test.go")
			partialError := errors.New("callback failed after partial write")
			b.Operations = []ValidationOperation{{ID: "format", Revision: "source-effect-v1", Kind: BroadFormatter, Effect: ValidationSourceWrite, Changes: []policies.Change{{Path: "regression_test.go", Kind: "modify", Before: value.Hash([]byte("selected regression test")), After: value.Hash([]byte("formatted actual bytes")), BeforeMode: 0600, AfterMode: 0600}}, Paths: []string{"regression_test.go"}, Execute: func(context.Context) (value.Map, error) {
				if event == "no-effect-permission" {
					f.event = "permission"
					return nil, partialError
				}
				if err := os.WriteFile(changed, []byte("formatted actual bytes"), 0600); err != nil {
					return nil, err
				}
				if event == "post-permission" {
					f.event = "permission"
				}
				if strings.HasPrefix(event, "partial-") {
					f.event = strings.TrimPrefix(event, "partial-")
					return nil, partialError
				}
				return value.Map{"path": "regression_test.go", "sha256": value.Hash([]byte("formatted actual bytes"))}, nil
			}}}
			tools, err := r.RepositoryTools(event != "readonly", request)
			if err != nil {
				t.Fatal(err)
			}
			if event == "permission" {
				f.event = "permission"
			}
			result, err := runValidation(validationTool(t, tools, "run_validation"), "format")
			bytes, readErr := os.ReadFile(changed)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if event == "readonly" || event == "permission" {
				if err == nil || string(bytes) != "selected regression test" {
					t.Fatal("denied callback mutated source", result, err, string(bytes))
				}
			} else if strings.HasPrefix(event, "partial-") || event == "no-effect-permission" {
				expectedBytes := "formatted actual bytes"
				if event == "no-effect-permission" {
					expectedBytes = "selected regression test"
				}
				if !errors.Is(err, partialError) || string(bytes) != expectedBytes || value.Obj(result)["effect"] != "uncertain-needs-reconciliation" || value.Obj(result)["effect_uncertain"] != true || value.Obj(value.Obj(value.Obj(result)["receipt"])["receipt"]) != nil || value.Obj(value.Obj(value.Obj(result)["receipt"])["execution_receipt"]) == nil || value.Obj(value.Obj(result)["lifecycle"])["code"] == nil {
					t.Fatal("partial write error lost post-observation, durable effect receipt, or invented callback evidence", result, err, string(bytes))
				}
			} else if event == "post-permission" {
				if err == nil || string(bytes) != "formatted actual bytes" || value.Obj(result)["effect"] != "uncertain-needs-reconciliation" || value.Obj(result)["effect_uncertain"] != true || value.Obj(value.Obj(value.Obj(result)["receipt"])["receipt"])["sha256"] != value.Hash(bytes) || value.Obj(value.Obj(result)["receipt"])["execution_receipt"] == nil {
					t.Fatal("post-write effect was lost or claimed successful", result, err, string(bytes))
				}
			} else if err != nil || string(bytes) != "formatted actual bytes" {
				t.Fatal(result, err, string(bytes))
			}
		})
	}
}
