package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

type failureEvidenceTailTestAPI struct {
	failureEvidenceTestAPI
	readTail func(string, int) (CIJobLogTail, error)
}

func (a failureEvidenceTailTestAPI) CIJobLogTail(_ context.Context, path string, limit int) (CIJobLogTail, error) {
	return a.readTail(path, limit)
}

func TestFailureEvidenceNamedJobTailPreservesLegacyPrefix(t *testing.T) {
	t.Parallel()
	const job, head, limit = "repos/o/r/actions/jobs/100", "failed-head", 16 << 10
	const failure = "--- FAIL: TestFixtureRound: label should be two\n"
	log := append(bytes.Repeat([]byte("a"), 19000), []byte(failure)...)
	api := failureEvidenceTailTestAPI{
		failureEvidenceTestAPI: failureEvidenceTestAPI{
			apiFunc: func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method == "GET" && path == job {
					return value.Map{"id": 100, "head_sha": head, "run_id": 11, "run_attempt": 2,
						"name": "Live fixture test", "status": "completed", "conclusion": "failure"}, nil
				}
				if method == "GET" && path == "repos/o/r/actions/runs/11/artifacts?per_page=16" {
					return value.Map{"total_count": 0, "artifacts": []any{}}, nil
				}
				return nil, errors.New("unexpected CI API read")
			},
			read: func(_ context.Context, path string, budget int) ([]byte, bool, error) {
				if path != job+"/logs" || budget != limit {
					return nil, false, errors.New("unexpected CI prefix request")
				}
				return log[:limit], true, nil
			},
		},
		readTail: func(path string, budget int) (CIJobLogTail, error) {
			if path != job+"/logs" || budget != limit {
				return CIJobLogTail{}, errors.New("unexpected CI tail request")
			}
			out := &ciLogTailOutput{nativeAPIOutput: nativeAPIOutput{digest: sha256.New()}, limit: budget}
			_, _ = out.Write(log[:17000])
			_, _ = out.Write(log[17000:])
			return CIJobLogTail{Bytes: out.tail, Total: out.count, SHA256: hex.EncodeToString(out.digest.Sum(nil))}, nil
		},
	}
	pull := Pull{Repository: "o/r", Head: head}
	snapshot := value.Map{"checks": []any{value.Map{"bucket": "fail", "job_id": 100, "run_id": 11,
		"attempt": 2, "job_attempt": 2, "app": "github-actions", "name": "Live fixture test", "conclusion": "failure"}}}
	for _, capture := range []struct {
		read func(context.Context, API, Pull, value.Map) (value.Map, error)
		tail bool
	}{{FailureEvidence, false}, {FailureEvidenceWithLogTails, true}} {
		evidence, err := capture.read(context.Background(), api, pull, snapshot)
		if err != nil {
			t.Fatal(err)
		}
		row := value.Obj(value.List(evidence["failures"])[0])
		window := value.Obj(row["log_window"])
		if row["truncated"] != true || row["log_ref"] != job+"/logs" || len(value.String(row["logs"])) != limit {
			t.Fatal("missing exact source and retained byte limit")
		}
		if capture.tail {
			if row["logs"] != string(log[len(log)-limit:]) || !value.Equal(window, value.Map{
				"start_byte": len(log) - limit, "total_bytes": len(log), "raw_sha256": value.Hash(log),
			}) {
				t.Fatal("bounded suffix lost the decisive failure or full-stream provenance")
			}
		} else if row["logs"] != string(log[:limit]) || window != nil {
			t.Fatal("the original CI prefix contract changed")
		}
	}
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
