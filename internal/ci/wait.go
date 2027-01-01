package ci

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Snapshot func(context.Context) (value.Map, error)
type WaitOptions struct {
	ClassificationTimeout time.Duration
	Poll                  time.Duration
	NoChecksGrace         time.Duration
	Progress              func(value.Map)
	Pause                 func(context.Context, time.Duration) error
}

func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Wait is the sole polling owner. It never reruns CI, starts repair agents, or
// restarts an elapsed observation on retry. Failed checks return for classification.
func Wait(ctx context.Context, observation *Observation, snapshot Snapshot, options WaitOptions) (value.Map, error) {
	if !fullSHA.MatchString(observation.Head) {
		return nil, errors.New("full pinned head SHA required")
	}
	interval := options.Poll
	if interval <= 0 {
		interval = 10 * time.Second
	}
	sleep := options.Pause
	if sleep == nil {
		sleep = pause
	}
	var last string
	var lastElapsed float64
	for {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		result, e := snapshot(ctx)
		if errors.Is(e, github.ErrAccessDenied) || errors.Is(e, os.ErrPermission) {
			return nil, errors.Join(e, observation.Denied())
		}
		if e != nil {
			return nil, e
		}
		status, e := observation.Update(result, options.Progress)
		if e != nil {
			return nil, e
		}
		result = value.Merge(result, value.Map{"observation": status})
		state := value.String(result["result"])
		elapsed, _ := number(status["elapsed_seconds"])
		if state == "success" || state == "failure" || state == "head_changed" || (state == "no_checks" && elapsed >= options.NoChecksGrace.Seconds()) {
			return result, nil
		}
		if state != "pending" && state != "no_checks" {
			return result, errors.New("unsupported CI observation result")
		}
		remaining, _ := number(status["remaining_seconds"])
		if remaining <= 0 {
			result["result"], result["last_state"] = "timeout", state
			pending := []any{}
			for _, raw := range value.List(result["checks"]) {
				if value.Obj(raw)["bucket"] == "pending" {
					pending = append(pending, raw)
				}
			}
			result["pending_checks"] = pending
			return result, nil
		}
		if options.Progress != nil && (state != last || elapsed-lastElapsed >= 60) {
			options.Progress(value.Map{"result": state, "head": observation.Head, "elapsed_seconds": elapsed, "check_count": len(value.List(result["checks"]))})
			last, lastElapsed = state, elapsed
		}
		delay := interval
		if max := time.Duration(remaining * float64(time.Second)); delay > max {
			delay = max
		}
		if e = sleep(ctx, delay); e != nil {
			return result, e
		}
	}
}
