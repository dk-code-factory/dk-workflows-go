package workflow

import (
	"context"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFeedbackValidationRecipes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, req := nativeValidationFixture(t, "local", map[string]string{"answer.go": "package fixture\n"}, config.GoTestSelection{Path: "answer_test.go", Name: "TestAnswer"})
	r.Engine = &Engine{Config: r.Validation.Config}
	req.Validation.TargetedTests = nil
	profile, err := r.Validation.Config.Validation("", "", req.Validation)
	if err != nil {
		t.Fatal(err)
	}
	req.ValidationProfile = &profile
	vet := []any{"go", "vet", "-mod=readonly", "-p=1", "./..."}
	options := value.Map{"additional_validation_commands": []any{vet, vet}}
	req.Invocation = config.Invocation{Skill: "dk-workflows:dk-pr-fix", Options: value.Map{"simplification": value.Map{"enabled": false}, "tasks": []any{value.Map{"skill": addressSkill, "options": options}}, "finalizers": []any{}}}
	calls, err := r.localFixValidationRequests(ctx, req)
	if err != nil || len(calls) != 2 || calls[0].Inputs["operation"] != "go-suite" || calls[1].Inputs["operation"] != "go-lint" {
		t.Fatalf("calls=%v error=%v", calls, err)
	}
	child := req
	child.Invocation = config.Invocation{Skill: addressSkill, Options: options}
	if r.requireFeedbackValidation(ctx, child) == nil {
		t.Fatal("unvalidated feedback admitted")
	}
	out, err := r.runValidation(ctx, calls[1])
	if err != nil || !out.Complete {
		t.Fatalf("out=%v err=%v", out, err)
	}
	store, err := r.Validation.executionStore()
	if err != nil {
		t.Fatal(err)
	}
	ref := value.Obj(value.Obj(out.Report["validation"])["execution_receipt"])
	if err = store.ValidateProjectExecutionReference(ctx, calls[1].ID, ref); err != nil {
		t.Fatal(err)
	}
	if err = r.requireFeedbackValidation(context.WithValue(ctx, feedbackValidationKey{}, []string{"go-lint"}), child); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []any{[]any{"codex"}, []any{"sh", "-c", "go vet ./..."}, []any{"unknown"}, append(vet, "-x")} {
		options["additional_validation_commands"] = []any{vet, bad}
		if calls, err := r.localFixValidationRequests(ctx, req); err == nil || calls != nil {
			t.Fatalf("admitted %v", bad)
		}
	}
	options["additional_validation_commands"] = []any{vet}
	req.ValidationProfile.BroadLocation = "ci"
	if _, err = r.localFixValidationRequests(ctx, req); err == nil {
		t.Fatal("local command admitted under CI profile")
	}
}
