package ci

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"strings"
	"testing"
)

func TestEveryFailureRequiresFreshExactIssueProof(t *testing.T) {
	t.Parallel()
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

func TestUnsupportedRawStatesCannotRetainAcceptedVerdicts(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"known_flakes", "accepted_exceptions", "unknown", ""} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			snapshot := value.Map{"head": strings.Repeat("a", 40), "result": state, "checks": []any{value.Map{"bucket": "pass"}}}
			out := Evaluate(snapshot, nil, nil, "github.com/o/r", nil)
			if out["result"] != "failure" || out["raw_result"] != state || len(value.List(out["blockers"])) == 0 {
				t.Fatal(out)
			}
		})
	}
}

func TestTimeoutSurvivesEvaluationOfPendingRawSnapshot(t *testing.T) {
	t.Parallel()
	pending := []any{value.Map{"bucket": "pending", "name": "test"}}
	snapshot := value.Map{"head": strings.Repeat("a", 40), "result": "timeout", "raw_result": "pending", "last_state": "pending", "pending_checks": pending, "checks": pending, "observation": value.Map{"remaining_seconds": 0}}
	out := Evaluate(snapshot, nil, nil, "github.com/o/r", nil)
	if out["result"] != "timeout" || out["raw_result"] != "pending" || out["last_state"] != "pending" || !value.Equal(out["pending_checks"], pending) || !value.Equal(out["observation"], snapshot["observation"]) || len(value.List(out["blockers"])) == 0 {
		t.Fatal(out)
	}
}
