package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestAtomicWritesPrivateAndCorruptionIsNeverReset(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestDurabilityBarrierIncludesAncestorsAndPropagatesFailures(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	// This directory exists before Atomic, as publication's workflow-* does.
	scope, err := os.MkdirTemp(alias, "workflow-")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(scope, "nested", "operation.json")
	if err := Atomic(path, []byte("existing")); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := atomic(path, []byte("pending"), func(p string) error {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "pending" {
			t.Fatal("directory barrier ran before publication", string(data), err)
		}
		got = append(got, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	canonicalScope := filepath.Join(root, filepath.Base(scope))
	want := []string{filepath.Join(canonicalScope, "nested"), canonicalScope, root}
	if len(got) <= len(want) || !reflect.DeepEqual(got[:len(want)], want) || got[len(got)-1] != string(filepath.Separator) {
		t.Fatal("missing directory durability barrier", got)
	}
	failure := errors.New("parent sync failed")
	if err := atomic(path, []byte("pending"), func(p string) error {
		if p == root {
			return failure
		}
		return nil
	}); !errors.Is(err, failure) {
		t.Fatal("lost parent sync failure", err)
	}
}
