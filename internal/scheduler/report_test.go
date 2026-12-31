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
