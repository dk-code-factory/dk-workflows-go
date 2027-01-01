package diagnostics

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRecoveryPrivacy(t *testing.T) {
	t.Parallel()
	for code, err := range map[string]error{"evidence_missing": os.ErrNotExist, "evidence_unavailable": os.ErrPermission, "unclassified_failure": errors.New("evidence_missing private text")} {
		result := Failure(fmt.Errorf("private text: %w", err), "task-id")
		d := value.Obj(result["diagnostic"])
		if d["code"] != code || d["dispatched"] != nil || d["outcome"] != "unknown" || strings.Contains(fmt.Sprint(result), "private text") {
			t.Fatal(result)
		}
	}
	if value.Obj(Condition("allowance_exhausted")["action"])["kind"] != "human_input" {
		t.Fatal("automatic reset")
	}
}

func TestBoundDiagnostics(t *testing.T) {
	t.Parallel()
	original := errors.New("private text")
	typed := Bind(original, "execution_evidence_invalid", "one", "two")
	wrapped := Bind(fmt.Errorf("wrapped: %w", typed), "configuration_invalid", "two", "three")
	args := []string{"--input", "one", "--run=abc", "--options", "four", "--body", "private text", "--", "--input", "private text"}
	result := CLI(wrapped, args)
	d := value.Obj(result["diagnostic"])
	refs := value.Obj(d["action"])["artifacts"]
	if !errors.Is(wrapped, original) || d["code"] != "execution_evidence_invalid" || d["dispatched"] != false || !value.Equal(refs, []string{"one", "two", "three", "run:abc", "four"}) || strings.Contains(fmt.Sprint(result), "private text") {
		t.Fatal(result)
	}
	for code, err := range map[string]error{"evidence_unavailable": os.ErrNotExist, "preparation_invalid": original} {
		m := Preparation(err, args)
		problem := value.Obj(m["diagnostic"])
		if m["status"] != "error" || problem["dispatched"] != false || problem["code"] != code || strings.Contains(fmt.Sprint(m), "private text") {
			t.Fatal(m)
		}
	}
}
