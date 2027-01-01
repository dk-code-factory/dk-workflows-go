package service

import (
	"context"
	"errors"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
)

func (s *Server) scan(ctx context.Context, p scheduler.Poll, since int64) ([]scheduler.Observation, error) {
	gate, err := s.verify(ctx, p.Repository, p.Directory)
	if err != nil {
		return nil, err
	}
	gate, err = s.App.Attach(ctx, p.Repository, gate, p.Pin)
	if err != nil {
		return nil, err
	}
	changes, err := s.App.Changes(ctx, gate, since)
	if err != nil {
		return nil, err
	}
	out := make([]scheduler.Observation, 0, len(changes))
	for _, v := range changes {
		if err := s.intakePull(ctx, p, gate, v); err != nil {
			return nil, err
		}
		if err := s.intakeIssue(ctx, p, gate, v); err != nil {
			return nil, err
		}
		out = append(out, scheduler.Observation{Number: v.Number, Pull: v.Pull != nil, Closed: v.State == "closed", Updated: v.Updated.Unix()})
	}
	policy, err := gate.Current()
	if err == nil && policy.Permissions["monitor_merges"] {
		if err = s.monitor(ctx, gate, p.Directory); err != nil {
			return nil, err
		}
	}
	if err == nil && since == 0 && len(policy.Improvements) > 0 && policy.Intake["propose_improvements"] {
		if _, e := s.improvements(ctx, p.Repository, true); e != nil && s.Log != nil {
			s.Log.Warn("improvement assessment blocked", "repository", p.Repository)
		}
	}
	return out, err
}

type scanner func(context.Context, scheduler.Poll, int64) ([]scheduler.Observation, error)

func (s *Server) pollOnce(ctx context.Context, now func() time.Time, scan scanner) error {
	interval := s.PollInterval
	if interval == 0 {
		interval = time.Minute
	}
	polls, err := s.Queue.Polls(ctx)
	if err != nil {
		return err
	}
	for _, p := range polls {
		start := now()
		if start.Unix() < max(p.Limited, p.Due) {
			continue
		}
		status, err := s.Queue.Status(ctx)
		if err != nil || status.Mode != "active" {
			return err
		}
		since := p.Cursor
		full := p.Reconciled == 0 || start.Unix()-p.Reconciled >= 3600
		if full {
			since = 0
		}
		call, cancel := context.WithTimeout(ctx, 5*time.Minute)
		items, err := scan(call, p, since)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			delay := min(30*time.Minute, interval<<min(p.Failures, 10))
			due := now().Add(delay)
			var limited *github.RateLimit
			if errors.As(err, &limited) {
				if limited.Until.After(due) {
					due = limited.Until
				}
				return s.Queue.DeferPoll(ctx, p, due, limited.Until)
			}
			if err = s.Queue.DeferPoll(ctx, p, due, time.Time{}); err != nil {
				return err
			}
			continue
		}
		if err = s.Queue.SavePoll(ctx, p, items, full, start.Add(interval)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) poll(ctx context.Context) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if err := s.pollOnce(ctx, time.Now, s.scan); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}
