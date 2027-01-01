package ci

import (
	"context"
	"errors"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type skipDiscoveryKey struct{}

// WithoutDiscovery suppresses new issue searches. Linked issues are still
// refreshed and evidence must still cover every failure.
func WithoutDiscovery(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipDiscoveryKey{}, true)
}

type diagnosticsKey struct{}

// ClassifyTerminal keeps diagnostics separate from the decision. A reader
// finishing after its deadline can never return an accepted result or proof.
func ClassifyTerminal(ctx context.Context, timeout time.Duration, progress func(value.Map), snapshot value.Map, run func(context.Context) (value.Map, error)) (value.Map, error) {
	start := time.Now()
	phase := "classification"
	partial := value.Map{}
	ctx = context.WithValue(ctx, diagnosticsKey{}, partial)
	result, err := Classify(ctx, timeout, func(event value.Map) {
		phase = value.String(event["phase"])
		if progress != nil {
			progress(event)
		}
	}, func(call context.Context) (value.Map, error) {
		result, err := run(call)
		if saveErr := retainChecks(partial, err); saveErr != nil {
			return nil, errors.Join(err, saveErr)
		}
		return result, err
	})
	elapsed := time.Since(start)
	timedOut := err != nil && (errors.Is(ctx.Err(), context.DeadlineExceeded) || timeout > 0 && elapsed >= timeout)
	if result == nil {
		result = Evaluate(snapshot, nil, nil, "", nil)
	}
	if path := partial["evidence_file"]; path != nil {
		result["evidence_file"] = path
	}
	if err != nil {
		result["result"] = "failure"
		result["ignored_failures"] = []any{}
		for _, key := range []string{"targets_file", "discovery", "issue_errors"} {
			if v, ok := partial[key]; ok {
				result[key] = v
			}
		}
		result["blockers"] = append(value.List(partial["blockers"]), value.Map{"reason": err.Error()})
	}
	report := value.Map{"timeout_seconds": timeout.Seconds(), "elapsed_seconds": elapsed.Round(100 * time.Millisecond).Seconds(), "phase": phase, "timed_out": timedOut}
	if timedOut {
		report["next_action"] = "Inspect the retained evidence and narrow flake discovery or repair incomplete test reports."
	}
	result["classification"] = report
	return result, err
}
