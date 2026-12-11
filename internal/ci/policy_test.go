package ci

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"strings"
	"testing"
)

func TestEveryFailureRequiresFreshExactIssueProof(t *testing.T) {
	head := strings.Repeat("a", 40)
	snapshot := value.Map{"head": head, "result": "failure", "checks": []any{value.Map{"bucket": "fail", "link": "job-url"}}}
	test := value.Map{"test": "TestRace", "signature": "timeout", "outcome": "fail"}
	report := value.Map{"complete": true, "tests": []any{test}}
	evidence := value.Map{"repo": "github.com/o/r", "head": head, "checks": []any{value.Map{"link": "job-url", "run_id": 1, "attempt": 1, "job_id": 2, "workflow": ".github/workflows/ci.yml", "job": "test", "status": "completed", "conclusion": "failure", "steps": []any{value.Map{"number": 1, "status": "completed", "conclusion": "failure", "report": report}}}}}
	entry := value.Map{"workflow": ".github/workflows/ci.yml", "job": "test", "test": "TestRace", "signature": "timeout", "active": true, "issue_state": "open", "checked_at": "now", "proof": "exact declaration", "issue_url": "https://github.com/o/r/issues/1"}
	verification := value.Map{"checked_at": "now", "entries": []any{entry}}
	if out := Evaluate(snapshot, evidence, verification, "github.com/o/r", nil); out["result"] != "known_flakes" {
		t.Fatal(out)
	}
	entry["checked_at"] = "yesterday"
	if out := Evaluate(snapshot, evidence, verification, "github.com/o/r", nil); out["result"] != "failure" || len(value.List(out["blockers"])) == 0 {
		t.Fatal(out)
	}
	entry["checked_at"] = "now"
	report["complete"] = false
	if out := Evaluate(snapshot, evidence, verification, "github.com/o/r", nil); out["result"] != "failure" {
		t.Fatal("incomplete report waived", out)
	}
}
