package service

import (
	"context"
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
	"time"
)

func TestPollRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	loc := storage.Locations{Home: t.TempDir()}
	var s Server
	restart := func() {
		if s.Queue != nil {
			if err := s.Queue.Close(); err != nil {
				t.Fatal(err)
			}
		}
		q, err := scheduler.Open(ctx, loc, 0)
		if err != nil {
			t.Fatal(err)
		}
		s.Queue = q
	}
	restart()
	defer func() { s.Queue.Close() }()
	const repo = "github.com/o/r"
	if err := s.Queue.PinInstallation(ctx, repo, t.TempDir(), value.Hash([]byte("pin"))); err != nil {
		t.Fatal(err)
	}
	clock := time.Now()
	now := func() time.Time { return clock }
	calls := 0
	var since int64
	var failure error
	items := []scheduler.Observation{{Number: 1, Updated: 10}, {Number: 2, Updated: 15, Pull: true}}
	scan := func(_ context.Context, p scheduler.Poll, cursor int64) ([]scheduler.Observation, error) {
		calls++
		since = cursor
		return items, failure
	}
	step := func(seconds, want int) {
		clock = clock.Add(time.Duration(seconds) * time.Second)
		if err := s.pollOnce(ctx, now, scan); err != nil || calls != want {
			t.Fatalf("step %d calls=%d want=%d err=%v", seconds, calls, want, err)
		}
	}
	step(0, 1)
	step(59, 1)
	step(1, 2)
	if since != 15 {
		t.Fatal(since)
	}
	items = []scheduler.Observation{{Number: 2, Updated: 20, Closed: true, Pull: true}}
	failure = errors.New("outage")
	step(60, 3)
	step(60, 4)
	restart()
	step(119, 4)
	got, err := s.Queue.Observations(ctx, repo, 0)
	if err != nil || len(got) != 2 || got[1].Closed {
		t.Fatal(got, err)
	}
	failure = &github.RateLimit{Until: clock.Add(600 * time.Second)}
	step(1, 5)
	if err = s.Queue.PinInstallation(ctx, "github.com/o/other", t.TempDir(), value.Hash([]byte("pin2"))); err != nil {
		t.Fatal(err)
	}
	restart()
	step(598, 5)
	failure = nil
	step(1, 7)
	if since != 15 {
		t.Fatal(since)
	}
	got, err = s.Queue.Observations(ctx, repo, 0)
	if err != nil || len(got) != 2 || !got[1].Closed {
		t.Fatal(got, err)
	}
	if err = s.Queue.Mode(ctx, "paused"); err != nil {
		t.Fatal(err)
	}
	step(3601, 7)
	if err = s.Queue.Mode(ctx, "active"); err != nil {
		t.Fatal(err)
	}
	step(0, 9)
	got, err = s.Queue.Observations(ctx, repo, 0)
	if err != nil || len(got) != 1 || since != 0 {
		t.Fatal(got, since, err)
	}
}
