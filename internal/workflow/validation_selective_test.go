package workflow

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestValidationRuntimeRefreshKeepsUnrelatedRecipesIndependent(t *testing.T) {
	t.Parallel()
	r, request := nativeValidationFixture(t, "local", map[string]string{"answer.go": "package fixture\n", "answer_test.go": "package fixture\nimport \"testing\"\nfunc TestSelected(t *testing.T){}\n"}, config.GoTestSelection{Path: "answer_test.go", Name: "TestSelected"})
	calls := 0
	original := ValidationOperation{ID: "format", Revision: "original", Kind: BroadFormatter, Effect: ValidationReadOnly, Paths: []string{"answer.go"}, Execute: func(context.Context) (value.Map, error) { calls++; return value.Map{"complete": true}, nil }}
	r.Validation.Operations = []ValidationOperation{original}
	tools, err := r.RepositoryTools(false, request)
	if err != nil {
		t.Fatal(err)
	}
	run := validationTool(t, tools, "run_validation")
	refresh := validationTool(t, tools, "refresh_validation")
	id := GoTestOperationID(request.ValidationProfile.TargetedTests[0])
	if _, err = runValidation(run, "format"); err != nil || calls != 1 {
		t.Fatal("custom control", err, calls)
	}
	for _, mode := range []string{"revision", "removed", "invalid", "new"} {
		switch mode {
		case "revision":
			r.Validation.Operations[0].Revision = "changed"
		case "removed":
			r.Validation.Operations = nil
		case "invalid":
			bad := original
			bad.Effect = ""
			bad.Execute = nil
			r.Validation.Operations = []ValidationOperation{bad}
		case "new":
			r.Validation.Operations = []ValidationOperation{original, {ID: "new-operation"}}
		}
		if _, err = runValidation(run, id); err != nil {
			t.Fatal("unrelated catalog change revoked native test", mode, err)
		}
		if _, err = refresh.Execute(context.Background(), json.RawMessage(`{}`)); err != nil {
			t.Fatal("unrelated catalog change blocked refresh", mode, err)
		}
		if _, err = runValidation(run, id); err != nil {
			t.Fatal("native selection not refreshed independently", mode, err)
		}
		if mode != "new" {
			if _, err = runValidation(run, "format"); err == nil {
				t.Fatal("changed original custom authority re-admitted", mode)
			}
		}
		if _, err = runValidation(run, "new-operation"); err == nil {
			t.Fatal("new operation expanded accepted authority")
		}
	}
	if calls != 1 {
		t.Fatal("changed custom recipe ran", calls)
	}
}
