package workflow

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRetryInspection(t *testing.T) {
	t.Parallel()
	testRetryInspection(t, false)
}

func TestExplicitRetryInspection(t *testing.T) {
	t.Parallel()
	testRetryInspection(t, true)
}

func testRetryInspection(t *testing.T, user bool) {
	head := strings.Repeat("a", 40)
	loc := storage.Locations{Home: t.TempDir()}
	r := Runtime{Locations: loc, Engine: &Engine{Config: config.Loader{Locations: loc}}, Directory: t.TempDir(), Repository: "github.com/o/r", PR: "https://github.com/o/r/pull/1"}
	pull := handlerPull(head)
	pull["changed_files"] = 1
	checks := []any{}
	responses := map[string]any{}
	for _, id := range []int{11, 10} {
		base := fmt.Sprintf("repos/o/r/actions/runs/%d", id)
		job := id * 10
		checks = append(checks, value.Map{"id": job, "head_sha": head, "name": "unit", "status": "completed", "conclusion": "failure", "app": value.Map{"slug": "github-actions", "id": 1}, "html_url": fmt.Sprintf("https://github.com/o/r/actions/runs/%d/job/%d", id, job)})
		run, jobs := flakeAttemptResponses(id, 1, job, head, knownFlakeWorkflow, "unit", "failure", "2026-01-01T00:00:00Z")
		run["conclusion"] = "failure"
		hidden := value.Merge(value.Obj(value.List(jobs["jobs"])[0]), value.Map{"id": job + 1, "name": "hidden"})
		jobs["jobs"] = append(value.List(jobs["jobs"]), hidden)
		jobs["total_count"] = 2
		responses[base], responses[base+"/attempts/1"], responses[base+"/attempts/1/jobs?per_page=100"] = run, run, jobs
	}
	archive := makeFlakeArchive(t, "unit", "TestIntermittent", "private log", "fail")
	files := 0
	sends := 0
	write := false
	allowSend := false
	changed, missing := false, false
	r.API = repairEvidenceAPI{call: func(_ context.Context, method, path string, _ value.Map) (any, error) {
		if method == "POST" && allowSend && path == "repos/o/r/actions/runs/10/rerun-failed-jobs" {
			sends++
			return nil, fmt.Errorf("lost response")
		}
		if method != "GET" {
			t.Fatal(method)
		}
		switch {
		case path == "repos/o/r":
			return value.Map{"permissions": value.Map{"push": write}}, nil
		case path == "repos/o/r/pulls/1":
			return pull, nil
		case path == "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": strings.Repeat("b", 40)}}, nil
		case path == "repos/o/r/git/ref/heads/topic":
			return value.Map{"object": value.Map{"sha": head}}, nil
		case strings.Contains(path, "/check-runs?"):
			return value.Map{"total_count": len(checks), "check_runs": checks}, nil
		case strings.Contains(path, "/status?"):
			return value.Map{"total_count": 0, "statuses": []any{}}, nil
		case path == "repos/o/r/pulls/1/files?per_page=100&page=1":
			files++
			patch := "private patch"
			if changed && files%2 == 0 {
				patch += " drift"
			}
			return []any{value.Map{"filename": "a.go", "status": "modified", "patch": patch}}, nil
		}
		if responses[path] == nil {
			t.Fatal(path)
		}
		return responses[path], nil
	}, read: func(_ context.Context, path string, _ int) ([]byte, bool, error) {
		if !strings.HasSuffix(path, "/logs") {
			t.Fatal(path)
		}
		return archive, missing && strings.Contains(path, "/10/"), nil
	}}
	decision, err := github.CheckSnapshot(t.Context(), r.API, github.Pull{Repository: "o/r", Head: head, URL: r.PR})
	if err != nil {
		t.Fatal(err)
	}
	inspect := func() (value.Map, error) { return r.InspectRetry(t.Context(), head, decision, nil) }
	result, err := inspect()
	runs := value.List(result["runs"])
	if err != nil || len(runs) != 2 || len(value.List(result["blockers"])) != 0 || result["ci_satisfied"] != false || strings.Contains(fmt.Sprint(result), "private patch") {
		t.Fatal(err, result)
	}
	for i, raw := range runs {
		run := value.Obj(raw)
		if value.Int(run["run_id"]) != 10+i || len(value.List(run["jobs"])) != 2 || !value.Text(run["capture"]) {
			t.Fatal(run)
		}
		for _, key := range []string{"archive_file", "source_file"} {
			file := value.String(run[key])
			data, err := os.ReadFile(file)
			if err != nil || !strings.Contains(file, value.Hash(data)) {
				t.Fatal(file, err)
			}
		}
	}
	again, err := inspect()
	if err != nil || again["capture"] != result["capture"] {
		t.Fatal("unstable inspection", err)
	}
	missing = true
	partial, err := inspect()
	if err != nil || len(value.List(partial["runs"])) != 1 || len(value.List(partial["blockers"])) != 1 {
		t.Fatal(err, partial)
	}
	missing = false
	// A new round has one failed job per workflow. Both diagnoses must be
	// valid before either operation is prepared.
	for _, id := range []int{10, 11} {
		jobs := value.Obj(responses[fmt.Sprintf("repos/o/r/actions/runs/%d/attempts/1/jobs?per_page=100", id)])
		jobs["total_count"] = 1
		jobs["jobs"] = value.List(jobs["jobs"])[:1]
	}
	round, err := inspect()
	if err != nil {
		t.Fatal(err)
	}
	assessments := []any{}
	for _, id := range []int{10, 11} {
		job := value.Map{"job_id": id * 10, "verdict": "unrelated", "retryable": true, "reason": "upstream error", "change_comparison": "only app code changed", "log_evidence": []any{value.Map{"member": "unit/3_Run go test.txt", "excerpt": "private log"}}}
		assessments = append(assessments, value.Map{"run_id": id, "attempt": 1, "jobs": []any{job}})
	}
	diagnosis := value.Map{"capture": round["capture"], "runs": assessments}
	prepare := func() (value.Map, error) { return r.PrepareRetries(t.Context(), head, decision, nil, diagnosis, 2) }
	prepared, err := prepare()
	if err != nil || len(value.List(prepared["operations"])) != 2 || prepared["ci_satisfied"] != false || strings.Contains(fmt.Sprint(prepared), "private log") {
		t.Fatal(prepared, err)
	}
	repeat, err := prepare()
	if err != nil || !value.Equal(prepared, repeat) {
		t.Fatal(repeat, err)
	}
	op := value.String(value.Obj(value.List(prepared["operations"])[0])["operation"])
	if user {
		selection := value.Map{"head": head, "run_id": 10, "attempt": 1, "user_retry": value.Map{"request_id": "ask-1", "source": "user message 1", "authorization": "Retry workflow 10 once"}}
		for _, change := range []value.Map{{"run_id": 99}, {"attempt": 2}, {"head": "other"}, {"user_retry": true}} {
			if _, err = r.PrepareSelectedRetry(t.Context(), head, decision, nil, diagnosis, 0, value.Merge(selection, change)); err == nil {
				t.Fatal(change)
			}
		}
		explicit, err := r.PrepareSelectedRetry(t.Context(), head, decision, nil, diagnosis, 0, selection)
		if err != nil || len(value.List(explicit["operations"])) != 1 || value.Obj(value.List(explicit["operations"])[0])["operation"] != op {
			t.Fatal(explicit, err)
		}
	}
	publish := func(reconcile bool) (value.Map, error) { return r.PublishRetry(t.Context(), head, op, reconcile) }
	if _, err := publish(true); err == nil {
		t.Fatal("reconciled unsent operation")
	}
	if _, err := publish(false); err == nil {
		t.Fatal("ignored write denial")
	}
	write = true
	savedArchive := archive
	archive = makeFlakeArchive(t, "unit", "TestIntermittent", "different logs", "fail")
	if _, err := publish(false); err == nil {
		t.Fatal("changed logs accepted")
	}
	archive = savedArchive
	// A sibling workflow's new attempt does not invalidate this diagnosis.
	sibling := value.Obj(checks[0])
	sibling["status"], sibling["conclusion"] = "in_progress", nil
	allowSend = true
	if _, err := publish(false); err == nil || sends != 1 {
		t.Fatal("expected lost response", sends, err)
	}
	if _, err := publish(false); err == nil || sends != 1 {
		t.Fatal("unknown outcome replayed", sends, err)
	}
	run := value.Obj(responses["repos/o/r/actions/runs/10"])
	run["run_attempt"] = 3
	if _, err := publish(true); err == nil {
		t.Fatal("accepted skipped attempt")
	}
	run["run_attempt"] = 2
	write = false
	receipt, err := publish(true)
	if err != nil || receipt["status"] != "verified" || sends != 1 || value.Int(value.Obj(receipt["receipt"])["attempt"]) != 2 {
		t.Fatal(receipt, err, sends)
	}
	var deadline any
	for i := 0; i < 2; i++ {
		o, _, err := r.openCIObservation(Request{}, github.Pull{URL: r.PR, Head: head}, op)
		if err != nil {
			t.Fatal(err)
		}
		o.Close()
		if o.Current["rerun"] == nil || o.Current["deadline"] == nil || i == 1 && !value.Equal(deadline, o.Current["deadline"]) {
			t.Fatal(o.Current)
		}
		deadline = o.Current["deadline"]
	}
	run["run_attempt"] = 1
	sibling["status"], sibling["conclusion"] = "completed", "failure"
	changed = true
	if _, err := inspect(); err == nil {
		t.Fatal("changed PR diff accepted")
	}
	changed = false
	pull["changed_files"] = 2
	if _, err := inspect(); err == nil {
		t.Fatal("incomplete files accepted")
	}
	pull["changed_files"] = 1
	checks = checks[:1]
	if _, err := inspect(); err == nil {
		t.Fatal("changed checks accepted")
	}
}
