package workflow

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func TestInvestigationRequiresEvidence(t *testing.T) {
	t.Parallel()
	v := value.Map{"diagnosis": "escaping lost", "reproduction": "existing parser fixture fails on escaped quote", "acceptance": []any{"round trip preserves bytes"}, "questions": []any{}}
	report := value.Map{"investigation": v, "evidence": []any{"parser_test.go"}}
	if _, err := issueInvestigation(report); err != nil {
		t.Fatal(err)
	}
	for k, data := range v {
		delete(v, k)
		if _, err := issueInvestigation(report); err == nil {
			t.Fatal(k)
		}
		v[k] = data
	}
	v["questions"] = []any{"Should invalid escapes be rejected?"}
	if got, err := issueInvestigation(report); err != nil || len(value.List(got["questions"])) != 1 {
		t.Fatal(got, err)
	}
	v["acceptance"] = []any{"x", " x"}
	if _, err := issueInvestigation(report); err == nil {
		t.Fatal("duplicate criterion")
	}
}
