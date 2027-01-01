package scheduler

import (
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"testing"
	"time"
)

func TestReportReplacesRecoveredSamples(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	q := open(t, loc)
	repo := spec("one").Repository
	now := time.Now()
	q.now = func() time.Time { return now }
	j := submit(t, q, spec("one"))
	c := claim(t, q, j.ID)
	if err := q.Observe(ctx, c, Metrics{"input_tokens": 100}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	r, err := q.Report(ctx)
	if err != nil || r.Total["long_wait_or_run"] != 1 {
		t.Fatal(r, err)
	}
	other := open(t, loc)
	other.now = q.now
	if err := other.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	r, err = other.Report(ctx)
	if err != nil || r.Total["recovery_backlog"] != 1 {
		t.Fatal(r, err)
	}
	fresh := claim(t, other, j.ID)
	if err = q.Observe(ctx, c, Metrics{}); !errors.Is(err, ErrOwner) {
		t.Fatal(err)
	}
	if err = other.Observe(ctx, fresh, Metrics{"input_tokens": 120}); err != nil {
		t.Fatal(err)
	}
	if err = other.Finish(ctx, fresh, "succeeded"); err != nil {
		t.Fatal(err)
	}
	s := spec("two")
	s.Repository = "github.com/o/other"
	submit(t, other, s)
	r, err = q.Report(ctx)
	if err != nil || r.Total["jobs"] != 2 || r.Total["completion_fraction"] != 0.5 || r.Total["input_tokens"] != 120 || r.Repositories[repo]["duration_seconds_sum"] != 3600 || r.Total["recovery_backlog"] != 0 {
		t.Fatal(r, err)
	}
}

func TestReportDistributions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := open(t, storage.Locations{Home: t.TempDir()})
	now := time.Now()
	q.now = func() time.Time { return now }
	for i, key := range []string{"one", "two", "three", "four"} {
		s := spec(key)
		if i > 1 {
			s.Repository = "github.com/o/other"
		}
		j := submit(t, q, s)
		c := claim(t, q, j.ID)
		now = now.Add(time.Duration(i+1) * time.Second)
		if i != 1 {
			if err := q.Observe(ctx, c, Metrics{"reported_usd": float64(i), "reported_receipts": 1, "charged_usd": 0}); err != nil {
				t.Fatal(err)
			}
		}
		if err := q.Finish(ctx, c, "succeeded"); err != nil {
			t.Fatal(err)
		}
	}
	r, err := q.Report(ctx)
	m := r.Total
	if err != nil || m["duration_seconds_p50"] != 2 || m["duration_seconds_p95"] != 4 || m["reported_usd_samples"] != 3 || m["reported_usd_p50"] != 2 || m["charged_usd_samples"] != 0 || r.Repositories["github.com/o/other"]["duration_seconds_p50"] != 3 {
		t.Fatal(r, err)
	}
}
