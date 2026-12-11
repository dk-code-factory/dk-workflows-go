package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestAtomicWritesPrivateAndCorruptionIsNeverReset(t *testing.T) {
	p := filepath.Join(t.TempDir(), "private", "state.json")
	if err := Write(p, value.Map{"kept": true}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if err := Atomic(p, []byte("{broken")); err != nil {
		t.Fatal(err)
	}
	called := false
	err = Mutate(context.Background(), p, value.Map{}, func(value.Map) error { called = true; return nil })
	if err == nil || called {
		t.Fatal("damaged state reset", err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "{broken" {
		t.Fatal("damaged evidence overwritten")
	}
}
func TestContendedLockHonorsCancellation(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock")
	unlock, err := Lock(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if second, err := Lock(ctx, p); !errors.Is(err, context.DeadlineExceeded) {
		if second != nil {
			second()
		}
		t.Fatal(err)
	}
}
