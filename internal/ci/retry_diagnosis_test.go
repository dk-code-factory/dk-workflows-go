package ci

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRetryDiagnoses(t *testing.T) {
	t.Parallel()
	var data bytes.Buffer
	bundle := zip.NewWriter(&data)
	member, err := bundle.Create("install/1_packages.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := member.Write([]byte("Temporary failure resolving mirror")); err != nil {
		t.Fatal(err)
	}
	if err := bundle.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), value.Hash(data.Bytes())+".zip")
	if err := os.WriteFile(file, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	runs, assessments := []any{}, []any{}
	for _, id := range []int{10, 11} {
		runs = append(runs, value.Map{"run_id": id, "attempt": 1, "jobs": []any{value.Map{"job_id": id * 10, "log_directory": "install"}}, "archive_file": file})
		assessments = append(assessments, value.Map{"run_id": id, "attempt": 1, "jobs": []any{value.Map{"job_id": id * 10, "verdict": "unrelated", "retryable": true, "reason": "DNS failure", "change_comparison": "No resolver or workflow changes", "log_evidence": []any{value.Map{"member": "install/1_packages.txt", "excerpt": "failure resolving"}}}}})
	}
	handoff := value.Map{"capture": "original", "runs": runs}
	diagnosis := value.Map{"capture": "original", "runs": assessments}
	validate := func() ([]value.Map, []any, error) { return RetryDiagnoses(t.Context(), handoff, diagnosis) }
	allowed, blocked, err := validate()
	if err != nil || len(allowed) != 2 || len(blocked) != 0 {
		t.Fatal(allowed, blocked, err)
	}
	first := value.Obj(assessments[0])
	job := value.Obj(value.List(first["jobs"])[0])
	citation := value.Obj(value.List(job["log_evidence"])[0])
	for _, verdict := range []string{"ambiguous", "caused_by_pr"} {
		job["verdict"] = verdict
		allowed, blocked, err := validate()
		if err != nil || len(allowed) != 1 || allowed[0]["run_id"] != 11 || len(blocked) != 1 {
			t.Fatal(allowed, blocked, err)
		}
	}
	job["verdict"] = "unrelated"
	for _, tc := range []struct {
		row value.Map
		key string
		bad any
	}{
		{diagnosis, "capture", "stale"}, {first, "run_id", 11}, {first, "attempt", 2}, {first, "jobs", []any{}}, {job, "job_id", 101}, {job, "change_comparison", " "}, {citation, "member", "foreign/1_packages.txt"}, {citation, "excerpt", "invented"},
	} {
		old := tc.row[tc.key]
		tc.row[tc.key] = tc.bad
		if _, _, err := validate(); err == nil {
			t.Fatal(tc.key)
		}
		tc.row[tc.key] = old
	}
	if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := validate(); err == nil {
		t.Fatal("accepted replaced archive")
	}
}
