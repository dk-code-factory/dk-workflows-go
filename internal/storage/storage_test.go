package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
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

func TestExistingOwnershipLockNeverCreatesAndRetainsExclusion(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "unknown", ".lock")
	if unlock, err := TryLockExisting(path); !errors.Is(err, os.ErrNotExist) {
		if unlock != nil {
			unlock()
		}
		t.Fatal("missing ownership accepted", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("unknown ownership created a directory", err)
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := TryLockExisting(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing file was recreated", err)
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 0 {
		t.Fatal("missing ownership file manufactured", entries, err)
	}
	unlock, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := TryLockExisting(path); !LockHeld(err) {
		if other != nil {
			other()
		}
		t.Fatal("retained owner bypassed", err)
	}
	unlock()
	unlock, err = TryLockExisting(path)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestOpenLockedRegularPreservesInodeAndRejectsSymlinkOrLiveOwner(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "owned-lock")
	if e := os.WriteFile(path, []byte("original"), 0640); e != nil {
		t.Fatal(e)
	}
	first, e := OpenLockedRegular(path)
	if e != nil {
		t.Fatal(e)
	}
	defer first.Close()
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, first.Fd(), syscall.F_GETFD, 0)
	if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
		t.Fatal("locked descriptor must close on exec", flags, errno)
	}
	if next, e := OpenLockedRegular(path); e == nil {
		next.Close()
		t.Fatal("live inode owner was bypassed")
	}
	link := path + "-alias"
	if e = os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
	if next, e := OpenLockedRegular(link); e == nil {
		next.Close()
		t.Fatal("symlink ownership was followed")
	}
	original, e := first.Stat()
	if e != nil {
		t.Fatal(e)
	}
	if e = first.Close(); e != nil {
		t.Fatal(e)
	}
	// A parallel Git fork may still hold the close-on-exec descriptor
	// between fork and exec. Only retry contention after closing the owner.
	deadline := time.Now().Add(time.Second)
	resumed, e := OpenLockedRegular(path)
	for LockHeld(e) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
		resumed, e = OpenLockedRegular(path)
	}
	if e != nil {
		t.Fatal(e)
	}
	defer resumed.Close()
	current, e := resumed.Stat()
	if e != nil || !os.SameFile(original, current) || current.Mode().Perm() != 0640 {
		t.Fatal("inode/mode changed", e)
	}
	raw, e := os.ReadFile(path)
	if e != nil || string(raw) != "original" {
		t.Fatal("content changed", string(raw), e)
	}
}

func TestResolveExistingRejectsDanglingLinksButAllowsMissingSuffixes(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(root, "future")
	if got, err := ResolveExisting(filepath.Join(alias, "future", "file")); err != nil || got != filepath.Join(missing, "file") {
		t.Fatal("future descendant did not resolve under existing target", got, err)
	}
	link := filepath.Join(t.TempDir(), "dangling")
	if err := os.Symlink(missing, link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, filepath.Join(link, "file")} {
		if got, err := ResolveExisting(path); err == nil {
			t.Errorf("treated dangling link as absent in %q", got)
		}
		if err := Outside(path, root); err == nil {
			t.Errorf("accepted %q as outside its target root", path)
		}
	}
}

func TestXDGTaskStateRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	loc := Locations{Home: t.TempDir(), Env: func(key string) string {
		if key == "XDG_STATE_HOME" {
			return root
		}
		return ""
	}}
	if got, err := loc.Path("tasks"); err != nil || got != filepath.Join(root, "dk-workflows", "v2") {
		t.Fatal(got, err)
	}
	root = "relative"
	if _, err := loc.Path("tasks"); err == nil {
		t.Fatal("relative XDG path accepted")
	}
}

func TestPinnedStorageLocations(t *testing.T) {
	t.Parallel()
	for domain, want := range map[string][3]string{
		"tasks":       {"STATE", ".local/state", "dk-workflows/v2"},
		"operations":  {"STATE", ".local/state", "dk-pr-skills/v2/operations"},
		"ci":          {"STATE", ".local/state", "dk-pr-skills/v2/ci"},
		"config":      {"CONFIG", ".config", "dk-workflows/v2"},
		"policies":    {"DATA", ".local/share", "codex-repo-rules"},
		"completion":  {"DATA", ".local/share", "dk-pr-iter/completion-prompts"},
		"legacy_runs": {"DATA", ".local/share", "dk-pr-iter"},
	} {
		home, base := t.TempDir(), ""
		loc := Locations{Home: home, Env: func(k string) string {
			if k == "XDG_"+want[0]+"_HOME" {
				return base
			}
			return "wrong"
		}}
		if got, e := loc.Path(domain); e != nil || got != filepath.Join(home, want[1], want[2]) {
			t.Fatal(domain, got, e)
		}
		base = t.TempDir()
		if got, e := loc.Path(domain); e != nil || got != filepath.Join(base, want[2]) {
			t.Fatal(domain, got, e)
		}
		base = "relative"
		if _, e := loc.Path(domain); e == nil {
			t.Fatal(domain)
		}
	}
	loc := Locations{Home: t.TempDir()}
	if got, e := loc.LegacyRoot("github.com/O/Repo"); e != nil || filepath.Base(got) != "Repo" {
		t.Fatal(got, e)
	}
	for _, repo := range []string{"github.com/../repo", "github.com//repo", "github.com/o/r/path", "bad host/o/r"} {
		if _, err := loc.LegacyRoot(repo); err == nil {
			t.Fatal(repo)
		}
	}
}
func TestPrivateMutationRollback(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "record")
	initial := value.Map{"count": 0}
	fail := errors.New("rollback")
	if err := Mutate(t.Context(), file, initial, func(m value.Map) error { m["count"] = 3; return fail }); !errors.Is(err, fail) || initial["count"] != 0 {
		t.Fatal(err, initial)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	results := make(chan error, 6)
	for range 6 {
		go func() {
			results <- Mutate(t.Context(), file, initial, func(m value.Map) error { m["count"] = value.Int(m["count"]) + 1; return nil })
		}()
	}
	for range 6 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if m, err := Read(file); err != nil || value.Int(m["count"]) != 6 {
		t.Fatal(m, err)
	}
}
