package github

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type failureEvidenceTestAPI struct {
	apiFunc
	read func(context.Context, string, int) ([]byte, bool, error)
}

func (a failureEvidenceTestAPI) CIResource(ctx context.Context, path string, limit int) ([]byte, bool, error) {
	return a.read(ctx, path, limit)
}

func TestFailureEvidenceRequiresJobLogs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "expired", err: errors.New("logs expired")},
		{name: "empty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const jobPath = "repos/o/r/actions/jobs/100"
			const head = "source-head"
			const jobName = "failed"
			api := failureEvidenceTestAPI{
				apiFunc: func(_ context.Context, method, path string, _ value.Map) (any, error) {
					if method != "GET" || path != jobPath {
						t.Fatalf("unexpected API call %s %s", method, path)
					}
					return value.Map{
						"id": 100, "head_sha": head, "run_id": 11, "run_attempt": 1,
						"name": jobName, "status": "completed", "conclusion": "failure",
					}, nil
				},
				read: func(_ context.Context, path string, limit int) ([]byte, bool, error) {
					if path != jobPath+"/logs" || limit != 16<<10 {
						t.Fatalf("unexpected resource request %s with limit %d", path, limit)
					}
					return nil, false, test.err
				},
			}
			snapshot := value.Map{"checks": []any{value.Map{
				"bucket": "fail", "job_id": 100, "run_id": 11, "attempt": 1, "job_attempt": 1,
				"app": "github-actions", "name": jobName, "conclusion": "failure",
			}}}
			evidence, err := FailureEvidence(context.Background(), api, Pull{Repository: "o/r", Head: head}, snapshot)
			if evidence != nil || err == nil || !strings.Contains(err.Error(), "failed job logs unavailable") {
				t.Fatalf("FailureEvidence = (%v, %v), want unavailable logs and no evidence", evidence, err)
			}
			if test.err != nil && !errors.Is(err, test.err) {
				t.Fatalf("FailureEvidence error %v does not retain %v", err, test.err)
			}
		})
	}
}
