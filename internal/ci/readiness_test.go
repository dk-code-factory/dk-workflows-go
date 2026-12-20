package ci

import (
	"errors"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestReadinessEvidenceRequiresSuccessfulSelectedChecks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, bucket, runStatus string
		missing                 bool
	}{
		{name: "skipped", bucket: "skipping", runStatus: "completed"},
		{name: "cancelled", bucket: "cancel", runStatus: "completed"},
		{name: "pending", bucket: "pending", runStatus: "in_progress"},
		{name: "missing required context", bucket: "pass", runStatus: "completed", missing: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			name := "required"
			if test.missing {
				name = "unrelated"
			}
			current := value.Map{
				"round_version": 1, "result": "success", "head": "published",
				"checks":          []any{value.Map{"name": name, "app_id": 7, "bucket": test.bucket}},
				"required_checks": []any{value.Map{"name": "required", "app_id": 7}},
				"workflows":       []any{value.Map{"run_id": 11, "attempt": 2, "status": test.runStatus, "conclusion": "success"}},
			}
			if proof, err := ReadinessEvidence(current, true); proof != "" || !errors.Is(err, ErrReadinessChecks) {
				t.Fatalf("incomplete current check obligations returned %q, %v", proof, err)
			}
		})
	}
}

func TestReadinessEvidenceRetainsExactHeadCheckSourcesAndAttempts(t *testing.T) {
	t.Parallel()
	snapshot := func(head string, attempt, app int) value.Map {
		return value.Map{
			"round_version": 1, "result": "success", "head": head, "required_checks": []any{},
			"checks": []any{value.Map{"name": "job", "app": "github-actions", "app_id": 7, "run_id": 11, "attempt": attempt, "job_attempt": attempt, "bucket": "pass"},
				value.Map{"name": "policy", "app_id": app, "bucket": "pass"}},
			"workflows": []any{value.Map{"run_id": 11, "workflow_id": 5, "attempt": attempt, "status": "completed", "conclusion": "success"}},
		}
	}
	accepted := snapshot("head", 3, 25)
	olderJob := snapshot("head", 4, 25)
	value.Obj(value.List(olderJob["checks"])[0])["job_attempt"] = 2
	for _, current := range []value.Map{snapshot("head", 2, 25), snapshot("head", 3, 99), olderJob} {
		if proof, err := ReadinessEvidence(current, true, accepted); proof != "" || !errors.Is(err, ErrReadinessChecks) {
			t.Fatalf("older attempt or different check source returned %q, %v", proof, err)
		}
	}
	if proof, err := ReadinessEvidence(snapshot("head", 4, 25), true, accepted, snapshot("head", 2, 25)); proof == "" || err != nil {
		t.Fatalf("newer successful attempt did not satisfy the accepted obligations: %q, %v", proof, err)
	}
	if proof, err := ReadinessEvidence(snapshot("new-head", 1, 99), true, accepted); proof == "" || err != nil {
		t.Fatalf("historical head supplied obligations for a new head: %q, %v", proof, err)
	}
}
