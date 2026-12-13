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
