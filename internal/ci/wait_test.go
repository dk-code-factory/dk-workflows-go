package ci

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestWaitUsesRetainedTimeAndOnlyOneExtension(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	head := strings.Repeat("a", 40)
	o, e := Open(storage.Locations{Home: t.TempDir()}, "", "https://github.com/o/r/pull/1", head, Options{Timeout: time.Second, Extension: time.Second, Clock: func() time.Time { return now }})
	if e != nil {
		t.Fatal(e)
	}
	defer o.Close()
	calls := 0
	result, e := Wait(context.Background(), o, func(context.Context) (value.Map, error) {
		calls++
		return value.Map{"head": head, "result": "pending", "checks": []any{value.Map{"bucket": "pending", "name": "test"}}}, nil
	}, WaitOptions{Poll: time.Second, Pause: func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }})
	if e != nil || result["result"] != "timeout" || calls != 3 || value.Int(o.Current["extensions"]) != 1 {
		t.Fatal(result, e, calls)
	}
}

func TestNoChecksGraceAcrossRestart(t *testing.T) {
	t.Parallel()
	now := time.Unix(1000, 0)
	loc := storage.Locations{Home: t.TempDir()}
	head := strings.Repeat("b", 40)
	open := func() *Observation {
		o, err := Open(loc, "", "https://github.com/o/r/pull/9", head, Options{Timeout: 2 * time.Minute, Clock: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	snapshot := func(context.Context) (value.Map, error) {
		return value.Map{"head": head, "result": "no_checks", "checks": []any{}}, nil
	}
	first := open()
	_, err := Wait(t.Context(), first, snapshot, WaitOptions{NoChecksGrace: time.Minute, Poll: 30 * time.Second, Pause: func(_ context.Context, d time.Duration) error {
		now = now.Add(d)
		return context.Canceled
	}})
	first.Close()
	if err != context.Canceled {
		t.Fatal(err)
	}
	resumed := open()
	defer resumed.Close()
	pauses := 0
	got, err := Wait(t.Context(), resumed, snapshot, WaitOptions{NoChecksGrace: time.Minute, Poll: 30 * time.Second, Pause: func(_ context.Context, d time.Duration) error {
		pauses++
		now = now.Add(d)
		return nil
	}})
	if err != nil || pauses != 1 || got["result"] != "no_checks" || value.Int(value.Obj(got["observation"])["elapsed_seconds"]) != 60 {
		t.Fatal(got, err, pauses)
	}
}
