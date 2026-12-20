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
