package ci

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func roundResult(head, state string, attempt int, buckets ...string) value.Map {
	checks := []any{}
	for n, bucket := range buckets {
		checks = append(checks, value.Map{"name": string(rune('a' + n)), "bucket": bucket, "workflow": 7, "run_id": 11, "attempt": attempt, "job_id": n + 1})
	}
	status, conclusion := "completed", "success"
	if state == "pending" {
		status, conclusion = "in_progress", ""
	} else if state == "failure" {
		conclusion = "failure"
	}
	return value.Map{"round_version": 1, "head": head, "result": state, "checks": checks, "workflows": []any{value.Map{"run_id": 11, "attempt": attempt, "workflow_id": 7, "status": status, "conclusion": conclusion}}}
}

func TestRoundWaitsForAllChecksAndRetainsAttemptsAcrossRestart(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	head := strings.Repeat("a", 40)
	now := time.Unix(1000, 0)
	options := Options{Timeout: time.Minute, Extension: time.Minute, Clock: func() time.Time { return now }}
	o, err := Open(loc, "", "https://github.com/o/r/pull/1", head, options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { o.Close() }()
	if _, err = Open(loc, "", o.PR, head, options); err == nil {
		t.Fatal("second round observer acquired active owner")
	}
	if _, err = o.Update(roundResult(head, "pending", 1, "fail", "pending"), nil); err != nil || o.RepairAllowed() {
		t.Fatal("failed check released pending sibling", o.Current, err)
	}
	deadline := o.Current["deadline"]
	o.Current["repair_usage"], o.Current["rerun_usage"] = 2, 1
	if _, err = o.Update(roundResult(head, "failure", 1, "fail", "pass"), nil); err != nil || !o.RepairAllowed() {
		t.Fatal("terminal failure did not release repair", o.Current, err)
	}
	o.Close()
	options.Timeout = time.Hour
	o, err = Open(loc, "", "https://github.com/o/r/pull/1", head, options)
	if err != nil || !value.Equal(o.Current["deadline"], deadline) || value.Int(o.Current["repair_usage"]) != 2 || value.Int(o.Current["rerun_usage"]) != 1 {
		t.Fatal("restart reset window or budgets", err)
	}
	if _, err = o.Update(roundResult(head, "pending", 2, "fail", "pending"), nil); err != nil || o.RepairAllowed() {
		t.Fatal("old terminal result released rerun", o.Current, err)
	}
	if _, err = o.Update(roundResult(head, "success", 1, "pass", "pass"), nil); err == nil {
		t.Fatal("old attempt accepted after rerun")
	}
	if _, err = o.Update(roundResult(head, "success", 2, "pass"), nil); err != nil || o.RepairAllowed() {
		t.Fatal("disappearing required check released round", o.Current, err)
	}
	if _, err = o.Update(roundResult(head, "success", 2, "pass", "pass"), nil); err != nil || !o.RepairAllowed() || value.Obj(o.Current["round"])["successful"] != true {
		t.Fatal(o.Current, err)
	}
}

func TestRoundMissingCancelledAndSkippedChecksCannotValidate(t *testing.T) {
	t.Parallel()
	for _, bucket := range []string{"cancel", "skipping", "missing"} {
		t.Run(bucket, func(t *testing.T) {
			t.Parallel()
			head := strings.Repeat("a", 40)
			o, err := Open(storage.Locations{Home: t.TempDir()}, "", "https://github.com/o/r/pull/1", head, Options{Timeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			defer o.Close()
			result := roundResult(head, "success", 1, bucket)
			if bucket == "missing" {
				result["checks"] = []any{}
			}
			if _, err = o.Update(result, nil); err != nil || o.RepairAllowed() || value.Obj(o.Current["round"])["successful"] == true || result["result"] == "success" {
				t.Fatal(result, o.Current, err)
			}
		})
	}
}

func TestRoundRequiredContextAndAppMustBePresent(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing", "wrong-app", "matching-app"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			head := strings.Repeat("a", 40)
			o, err := Open(storage.Locations{Home: t.TempDir()}, "", "https://github.com/o/r/pull/1", head, Options{Timeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			defer o.Close()
			result := roundResult(head, "success", 1, "pass")
			name := "a"
			if scenario == "missing" {
				name = "not-yet-created"
			}
			result["required_checks"] = []any{value.Map{"name": name, "app_id": 7}}
			if scenario == "matching-app" {
				value.Obj(value.List(result["checks"])[0])["app_id"] = 7
			}
			if _, err = o.Update(result, nil); err != nil || o.RepairAllowed() != (scenario == "matching-app") {
				t.Fatal(result, o.Current, err)
			}
		})
	}
}

func TestRoundAssignmentOwnershipSurvivesRestart(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	loc := storage.Locations{Home: t.TempDir()}
	o, err := Open(loc, "", "https://github.com/o/r/pull/1", head, Options{Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = o.Update(roundResult(head, "failure", 1, "fail"), nil); err != nil {
		t.Fatal(err)
	}
	if err = o.AdmitImplementation("original/repair-1"); err != nil {
		t.Fatal(err)
	}
	o.Close()
	o, err = Open(loc, "", "https://github.com/o/r/pull/1", head, Options{Timeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	if _, err = o.Update(roundResult(head, "failure", 1, "fail"), nil); err != nil {
		t.Fatal(err)
	}
	if err = o.AdmitImplementation("original/repair-2"); err == nil {
		t.Fatal("second assignment reused an unpublished round")
	}
	if err = o.AdmitImplementation("original/repair-1"); err != nil {
		t.Fatal("same retained assignment could not continue", err)
	}
	if _, err = o.Update(roundResult(head, "failure", 2, "fail"), nil); err != nil {
		t.Fatal(err)
	}
	if err = o.AdmitImplementation("original/repair-2"); err != nil {
		t.Fatal("new terminal attempt could not admit repair", err)
	}
}

func TestRoundWaitRetainsExtensionAndSupersededHeadHistory(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	now := time.Unix(1000, 0)
	head := strings.Repeat("a", 40)
	options := Options{Timeout: time.Second, Extension: time.Second, Clock: func() time.Time { return now }}
	o, err := Open(loc, "", "https://github.com/o/r/pull/1", head, options)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Wait(context.Background(), o, func(context.Context) (value.Map, error) {
		return roundResult(head, "pending", 1, "fail", "pending"), nil
	}, WaitOptions{Poll: time.Second, Pause: func(_ context.Context, duration time.Duration) error { now = now.Add(duration); return nil }})
	if err != nil || result["result"] != "timeout" || value.Int(o.Current["extensions"]) != 1 || o.RepairAllowed() {
		t.Fatal(result, err)
	}
	old := value.Clone(o.Current)
	o.Close()
	other := strings.Repeat("b", 40)
	o, err = Open(loc, "", "https://github.com/o/r/pull/1", other, options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = o.Update(roundResult(head, "success", 1, "pass"), nil); err == nil {
		t.Fatal("superseded head satisfied new round")
	}
	o.Close()
	o, err = Open(loc, "", "https://github.com/o/r/pull/1", head, options)
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	if !value.Equal(o.Current, old) {
		t.Fatal("returning head reset exhausted observation", o.Current, old)
	}
}
