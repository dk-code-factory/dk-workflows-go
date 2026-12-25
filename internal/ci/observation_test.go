package ci

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRetainedDeadlineAndSinglePendingExtension(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	now := time.Unix(1000, 0)
	options := Options{Timeout: time.Minute, Extension: time.Minute, Clock: func() time.Time { return now }}
	const pr = "https://github.com/o/r/pull/2"
	o, e := Open(loc, "", pr, "head", options)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = Open(loc, "", pr, "head", options); e == nil {
		t.Fatal("concurrent observer accepted")
	}
	result := value.Map{"result": "pending", "head": "head", "checks": []any{}}
	now = now.Add(time.Minute)
	status, e := o.Update(result, nil)
	if e != nil || value.Int(status["extensions"]) != 1 {
		t.Fatal(status, e)
	}
	o.Close()
	now = now.Add(time.Minute)
	o, e = Open(loc, "", pr, "head", options)
	if e != nil {
		t.Fatal(e)
	}
	status, e = o.Update(result, nil)
	if e != nil || value.Int(status["remaining_seconds"]) != 0 || value.Int(status["extensions"]) != 1 {
		t.Fatal(status, e)
	}
	o.Close()
	// Visiting a new head and returning must not reset the old window.
	o, e = Open(loc, "", pr, "new-head", options)
	if e != nil {
		t.Fatal(e)
	}
	o.Close()
	o, e = Open(loc, "", pr, "head", options)
	if e != nil {
		t.Fatal(e)
	}
	defer o.Close()
	if n, _ := number(o.Current["started"]); n != 1000 {
		t.Fatal("old budget reset", o.Current)
	}
}
func TestCorruptDeadlineAndDeniedAccessPreserved(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	const pr = "https://github.com/o/r/pull/1"
	o, e := Open(loc, "", pr, "head", Options{})
	if e != nil {
		t.Fatal(e)
	}
	if e = o.Denied(); e != nil {
		t.Fatal(e)
	}
	path := o.Path
	o.Close()
	if _, e = Open(loc, "", pr, "head", Options{}); e == nil {
		t.Fatal("denied access retried silently")
	}
	o, e = Open(loc, "", pr, "head", Options{RetryDenied: true})
	if e != nil {
		t.Fatal(e)
	}
	o.Close()
	m, e := storage.Read(path)
	if e != nil {
		t.Fatal(e)
	}
	value.Obj(m["current"])["deadline"] = 999
	if e = storage.Write(path, m); e != nil {
		t.Fatal(e)
	}
	before, _ := os.ReadFile(path)
	if _, e = Open(loc, "", pr, "head", Options{}); e == nil {
		t.Fatal("corrupt window reset")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("corrupt evidence changed")
	}
	want := filepath.Join(loc.Home, ".local/state/dk-pr-skills/v2/ci/github.com/o/r/ci-observations/pr-1.json")
	if path != want {
		t.Fatal(path, want)
	}
}

func TestObservationRevisitsMoveWindowsOutOfHistory(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	for i, head := range []string{"a", "b", "a", "b", "b", "a"} {
		o, err := Open(loc, "", "https://github.com/o/r/pull/2", head, Options{Timeout: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		o.Close()
		history := value.List(o.State["history"])
		if len(history) != min(i, 1) || len(history) > 0 && value.Obj(history[0])["head"] == head {
			t.Fatal("revisited head duplicated history", o.State)
		}
	}
}

func TestEmptyRoundWithObligationsStaysPending(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"fresh", "configured", "prior check", "prior attempt"} {
		o := Observation{Current: value.Map{}}
		result := value.Map{"round_version": 1, "result": "no_checks", "raw_result": "no_checks", "checks": []any{}}
		previous := value.Map{"round_version": 1, "result": "pending"}
		switch scenario {
		case "configured":
			result["required_checks"] = []any{value.Map{"name": "test"}}
		case "prior check":
			previous["checks"] = []any{value.Map{"name": "test", "bucket": "pending"}}
		case "prior attempt":
			previous["workflows"] = []any{value.Map{"run_id": 1, "attempt": 1}}
		}
		if err := o.updateRound(previous); err != nil {
			t.Fatal(err)
		}
		want := "pending"
		if scenario == "fresh" {
			want = "no_checks"
		}
		if err := o.updateRound(result); err != nil || result["result"] != want || result["raw_result"] != want {
			t.Fatal(scenario, result, err)
		}
	}
}
