package ci

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type lateReader struct {
	cancel context.CancelFunc
	calls  int
}

func (r *lateReader) Call(context.Context, string, string, value.Map) (any, error) {
	r.calls++
	r.cancel()
	return true, nil
}
func (r *lateReader) CIResource(context.Context, string, int) ([]byte, bool, error) {
	r.calls++
	r.cancel()
	return []byte("late"), false, nil
}
func (r *lateReader) CIJobLogTail(context.Context, string, int) (github.CIJobLogTail, error) {
	r.calls++
	r.cancel()
	return github.CIJobLogTail{Bytes: []byte("late")}, nil
}

func TestClassificationDeadline(t *testing.T) {
	t.Parallel()
	for _, timeout := range []time.Duration{0, -1} {
		if _, err := Classify(t.Context(), timeout, nil, func(context.Context) (bool, error) { t.Fatal("started invalid budget"); return true, nil }); err == nil {
			t.Fatal(timeout)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	result, err := Classify(ctx, time.Minute, nil, func(call context.Context) (bool, error) {
		deadline, _ := call.Deadline()
		parent, _ := ctx.Deadline()
		if !deadline.Equal(parent) {
			t.Fatal("extended caller deadline")
		}
		<-call.Done()
		return true, nil
	})
	if result || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(result, err)
	}
	for _, kind := range []string{"json", "resource", "tail"} {
		ctx, stop := context.WithCancel(t.Context())
		reader := &lateReader{cancel: stop}
		api := EvidenceAPI(reader)
		var progress []value.Map
		result, err := Classify(ctx, time.Minute, func(m value.Map) { progress = append(progress, m) }, func(call context.Context) (bool, error) {
			switch kind {
			case "json":
				if data, err := api.Call(call, "GET", "user", nil); data != nil || !errors.Is(err, context.Canceled) {
					t.Fatal(data, err)
				}
			case "resource":
				if data, _, err := api.(github.CIResourceAPI).CIResource(call, "logs", 1); data != nil || !errors.Is(err, context.Canceled) {
					t.Fatal(data, err)
				}
			case "tail":
				if data, err := api.(github.CIJobLogTailAPI).CIJobLogTail(call, "tail", 1); data.Bytes != nil || !errors.Is(err, context.Canceled) {
					t.Fatal(data, err)
				}
			}
			if _, err := api.Call(call, "GET", "again", nil); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			return true, nil
		})
		stop()
		if result || !errors.Is(err, context.Canceled) || reader.calls != 1 || len(progress) != 2 || progress[1]["classification_timeout"] != float64(60) || !value.Text(progress[1]["phase"]) || progress[1]["elapsed_seconds"] == nil {
			t.Fatal(result, err, reader.calls, progress)
		}
	}
}
