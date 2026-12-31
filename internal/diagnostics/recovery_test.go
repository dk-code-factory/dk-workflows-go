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
