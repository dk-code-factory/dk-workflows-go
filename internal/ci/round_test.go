package ci

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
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
	if _, err = o.Update(roundResult(head, "failure", 1, "fail", "pass"), nil); err != nil || !o.RepairAllowed() {
		t.Fatal("terminal failure did not release repair", o.Current, err)
	}
	o.Close()
	options.Timeout = time.Hour
	o, err = Open(loc, "", "https://github.com/o/r/pull/1", head, options)
	if err != nil || !value.Equal(o.Current["deadline"], deadline) {
		t.Fatal("restart reset observation window", err)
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
	if err = o.CheckImplementationOwner("original/repair-1"); !errors.Is(err, ErrImplementationRound) {
		t.Fatal("recovery acquired a never-admitted attempt", err)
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
	if err = o.CheckImplementationOwner("original/repair-2"); !errors.Is(err, ErrImplementationRound) {
		t.Fatal("recovery accepted a foreign owner", err)
	}
	if err = o.CheckImplementationOwner("original/repair-1"); err != nil {
		t.Fatal("recovery lost the retained owner", err)
	}
	if err = o.AdmitImplementation("original/repair-1"); err != nil {
		t.Fatal("same retained assignment could not continue", err)
	}
	if _, err = o.Update(roundResult(head, "failure", 2, "fail"), nil); err != nil {
		t.Fatal(err)
	}
	if err = o.CheckImplementationOwner("original/repair-1"); !errors.Is(err, ErrImplementationRound) {
		t.Fatal("recovery accepted ownership of a stale attempt", err)
	}
	if err = o.AdmitImplementation("original/repair-2"); err != nil {
		t.Fatal("new terminal attempt could not admit repair", err)
	}
}

func TestRoundRejectsDamagedAssignmentOwnershipOnRestart(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"implementation_owner", "implementation_attempts"} {
		t.Run(field, func(t *testing.T) {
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
			delete(value.Obj(o.Current["round"]), field)
			if err = storage.Write(o.Path, o.State); err != nil {
				t.Fatal(err)
			}
			o.Close()
			if reopened, err := Open(loc, "", "https://github.com/o/r/pull/1", head, Options{Timeout: time.Hour}); err == nil {
				reopened.Close()
				t.Fatal("damaged ownership admitted another observation")
			}
		})
	}
}

func TestRoundContinuationPreservesConsumedDevelopmentAllowances(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	pr, head, run := "https://github.com/o/r/pull/1", strings.Repeat("a", 40), "0123456789abcdef0123456789abcdef"
	store, err := tasks.New(loc, "github.com/o/r", pr, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = store.BindDevelopment(ctx, run, "github.com/o/r"); err != nil {
		t.Fatal(err)
	}
	capture := func(name string) tasks.Capture {
		t.Helper()
		c, err := tasks.CaptureSpec(ctx, value.Map{"repository": "github.com/o/r", "pr": pr, "task": value.Map{"id": name, "instructions": "Inspect the exact CI round"}, "skill": value.Map{"identity": "fixture:round", "resources": value.Map{}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "governing_inputs_complete": true, "cacheable": false})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	options := tasks.StartOptions{Run: run, Cycle: "1", Limits: value.Map{"ci_repairs_per_cycle": 1, "ci_reruns_per_head": 1}}
	if _, err = store.Start(ctx, capture("original"), options); err != nil {
		t.Fatal(err)
	}
	options.CIRepair = true
	if _, err = store.Start(ctx, capture("repair"), options); err != nil {
		t.Fatal(err)
	}
	options.CIRepair, options.CIRerun, options.Head = false, true, head
	if _, err = store.Start(ctx, capture("rerun"), options); err != nil {
		t.Fatal(err)
	}
	owner, err := tasks.NewRepository(loc, "github.com/o/r", "")
	if err != nil {
		t.Fatal(err)
	}
	before, err := owner.Read()
	if err != nil {
		t.Fatal(err)
	}
	o, err := Open(loc, "", pr, head, Options{Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = o.Update(roundResult(head, "pending", 1, "fail", "pending"), nil); err != nil {
		t.Fatal(err)
	}
	o.Close()
	o, err = Open(loc, "", pr, head, Options{Timeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	if _, err = o.Update(roundResult(head, "failure", 1, "fail", "pass"), nil); err != nil {
		t.Fatal(err)
	}
	if err = o.AdmitImplementation("original/repair"); err != nil {
		t.Fatal(err)
	}
	store, err = tasks.New(loc, "github.com/o/r", pr, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"repair", "rerun"} {
		options.CIRepair, options.CIRerun = kind == "repair", kind == "rerun"
		if _, err = store.Start(ctx, capture("second-"+kind), options); err == nil || !strings.Contains(err.Error(), "allowance exhausted") {
			t.Fatal("continuing observation reset original allowance", kind, err)
		}
	}
	after, err := owner.Read()
	if err != nil || !value.Equal(before["runs"], after["runs"]) || !value.Equal(before["go_development_reservations"], after["go_development_reservations"]) {
		t.Fatal("round continuation changed consumed original budgets", before, after, err)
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

func TestRoundKeepsExternalCheckSourcesAcrossRestart(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	head := strings.Repeat("a", 40)
	open := func() *Observation {
		t.Helper()
		o, err := Open(loc, "", "https://github.com/o/r/pull/1", head, Options{Timeout: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(o.Close)
		return o
	}
	check := func(app int, bucket string) value.Map {
		return value.Map{"name": "build", "app_id": app, "bucket": bucket}
	}
	update := func(o *Observation, state string, checks ...any) {
		t.Helper()
		if _, err := o.Update(value.Map{"head": head, "round_version": 1, "result": state, "checks": checks}, nil); err != nil {
			t.Fatal(err)
		}
	}
	o := open()
	update(o, "pending", check(11, "pending"))
	o.Close()
	o = open()
	update(o, "success", check(22, "pass"))
	if o.RepairAllowed() {
		t.Fatal("unrelated app cleared the missing check")
	}
	update(o, "success", check(22, "pass"), check(11, "pass"))
	if !o.RepairAllowed() {
		t.Fatal("both checks should release the gate")
	}
}

func TestLegacyRoundUsesOriginalSourceOnly(t *testing.T) {
	t.Parallel()
	for _, missing := range []bool{false, true} {
		t.Run(map[bool]string{true: "missing", false: "available"}[missing], func(t *testing.T) {
			t.Parallel()
			legacy := value.Map{"version": 1, "required": value.Map{"check:<nil>:build": true}, "attempts": value.Map{}}
			snapshot := func(app int) value.Map {
				return value.Map{"result": "success", "round_version": 1, "checks": []any{value.Map{"name": "build", "app_id": app, "bucket": "pass"}}}
			}
			o := Observation{Current: value.Map{"round": legacy}}
			if !missing {
				o.Current["last_result"] = snapshot(11)
			}
			err := o.updateRound(snapshot(22))
			if (err != nil) != missing || o.RepairAllowed() || !value.Equal(legacy["version"], 1) {
				t.Fatal(err, o.Current)
			}
		})
	}
}
