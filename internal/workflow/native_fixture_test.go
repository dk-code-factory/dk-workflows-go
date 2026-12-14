package workflow

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// recordManagedFixture supplies authoritative offline SDK observations for the
// explicit in-memory workers. It never changes reports/completion or original
// bytes, and never replaces existing real SDK authority (even when damaged).
func recordManagedFixture(t *testing.T, store *tasks.Store, r Request, out Outcome) Outcome {
	t.Helper()
	if out.NativeReceipt == nil {
		return out
	}
	old := value.String(out.NativeReceipt["taskId"])
	if old != "" && filepath.Base(old) == old {
		if _, err := os.Lstat(filepath.Join(filepath.Dir(store.Root), "native-results", old+".json")); err == nil {
			return out
		}
	}
	native := value.Clone(out.NativeReceipt).(value.Map)
	id := tasks.ID()
	native["taskId"] = id
	if out.Evidence == old {
		out.Evidence = id
	}
	if _, ok := native["text"]; !ok {
		native["text"] = string(out.Original)
	}
	if native["provider"] == nil {
		native["provider"] = "codex"
	}
	if native["agent"] == nil {
		native["agent"] = r.Role
	}
	cost := value.Obj(native["cost"])
	if cost == nil {
		cost = value.Map{}
		native["cost"] = cost
	}
	if cost["taskId"] == nil || cost["taskId"] == old {
		cost["taskId"] = id
	}
	for _, key := range []string{"provider", "agent"} {
		if cost[key] == nil {
			cost[key] = native[key]
		}
	}
	if err := storage.Write(filepath.Join(filepath.Dir(store.Root), "native-results", id+".json"), value.Map{"assignment": r.ID, "result": native}); err != nil {
		t.Fatal(err)
	}
	out.NativeReceipt = native
	return out
}
func managedFixtureWorker(t *testing.T, store *tasks.Store, worker Worker) Worker {
	return workerFunc(func(ctx context.Context, r Request) (Outcome, error) {
		out, err := worker.Execute(ctx, r)
		return recordManagedFixture(t, store, r, out), err
	})
}
