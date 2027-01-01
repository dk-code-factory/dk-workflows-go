package ci

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type classificationKey struct{}
type classification struct {
	start    time.Time
	seconds  float64
	progress func(value.Map)
}

// Classify gives one evidence pass a single monotonic deadline, including
// local work. A late success is unusable even if a reader ignored cancellation.
func Classify[T any](ctx context.Context, timeout time.Duration, progress func(value.Map), run func(context.Context) (T, error)) (T, error) {
	var zero T
	if timeout <= 0 {
		return zero, errors.New("classification timeout must be positive")
	}
	start := time.Now()
	call, cancel := context.WithDeadline(ctx, start.Add(timeout))
	defer cancel()
	call = context.WithValue(call, classificationKey{}, classification{start, timeout.Seconds(), progress})
	if err := Phase(call, "classification"); err != nil {
		return zero, err
	}
	result, err := run(call)
	if err != nil {
		return zero, err
	}
	if err := Phase(call, "classification result"); err != nil {
		return zero, err
	}
	return result, nil
}

func checkTime(ctx context.Context, phase string) error {
	err := ctx.Err()
	if deadline, ok := ctx.Deadline(); ok && err == nil && !time.Now().Before(deadline) {
		err = context.DeadlineExceeded
	}
	if err != nil {
		return fmt.Errorf("CI classification during %s: %w", phase, err)
	}
	return nil
}

// Phase reports only bounded, controller-supplied progress fields.
func Phase(ctx context.Context, phase string) error {
	if err := checkTime(ctx, phase); err != nil {
		return err
	}
	if c, ok := ctx.Value(classificationKey{}).(classification); ok && c.progress != nil {
		c.progress(value.Map{"phase": phase, "elapsed_seconds": time.Since(c.start).Round(100 * time.Millisecond).Seconds(), "classification_timeout": c.seconds})
		return checkTime(ctx, phase)
	}
	return nil
}

type evidenceAPI struct{ api github.API }

func (r evidenceAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	const phase = "GitHub evidence"
	if err := Phase(ctx, phase); err != nil {
		return nil, err
	}
	raw, err := r.api.Call(ctx, method, path, body)
	if expired := checkTime(ctx, phase); expired != nil {
		return nil, expired
	}
	return raw, err
}

type resourceReader struct{ resources github.CIResourceAPI }

func (r resourceReader) CIResource(ctx context.Context, path string, limit int) ([]byte, bool, error) {
	const phase = "workflow resource"
	if err := Phase(ctx, phase); err != nil {
		return nil, false, err
	}
	data, truncated, err := r.resources.CIResource(ctx, path, limit)
	if expired := checkTime(ctx, phase); expired != nil {
		return nil, false, expired
	}
	return data, truncated, err
}

type tailReader struct{ tails github.CIJobLogTailAPI }

func (r tailReader) CIJobLogTail(ctx context.Context, path string, limit int) (github.CIJobLogTail, error) {
	const phase = "job log tail"
	if err := Phase(ctx, phase); err != nil {
		return github.CIJobLogTail{}, err
	}
	tail, err := r.tails.CIJobLogTail(ctx, path, limit)
	if expired := checkTime(ctx, phase); expired != nil {
		return github.CIJobLogTail{}, expired
	}
	return tail, err
}

// EvidenceAPI preserves the underlying transport's optional reader capabilities.
func EvidenceAPI(api github.API) github.API {
	if api == nil {
		return nil
	}
	base := evidenceAPI{api}
	resources, ok := api.(github.CIResourceAPI)
	if !ok {
		if tails, ok := api.(github.CIJobLogTailAPI); ok {
			return struct {
				evidenceAPI
				tailReader
			}{base, tailReader{tails}}
		}
		return base
	}
	reads := struct {
		evidenceAPI
		resourceReader
	}{base, resourceReader{resources}}
	if tails, ok := api.(github.CIJobLogTailAPI); ok {
		return struct {
			evidenceAPI
			resourceReader
			tailReader
		}{base, reads.resourceReader, tailReader{tails}}
	}
	return reads
}
