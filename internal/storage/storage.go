// Package storage retains upstream XDG addresses and durable private writes.
package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type Locations struct {
	Home string
	Env  func(string) string
}

func Default() Locations { h, _ := os.UserHomeDir(); return Locations{h, os.Getenv} }
func (l Locations) Path(name string) (string, error) {
	entries := map[string][3]string{"tasks": {"STATE", ".local/state", "dk-workflows/v2"}, "config": {"CONFIG", ".config", "dk-workflows/v2"}, "operations": {"STATE", ".local/state", "dk-pr-skills/v2/operations"}, "ci": {"STATE", ".local/state", "dk-pr-skills/v2/ci"}, "policies": {"DATA", ".local/share", "codex-repo-rules"}, "completion": {"DATA", ".local/share", "dk-pr-iter/completion-prompts"}, "legacy_runs": {"DATA", ".local/share", "dk-pr-iter"}}
	entry, ok := entries[name]
	if !ok {
		return "", fmt.Errorf("unknown storage domain %q", name)
	}
	base := ""
	if l.Env != nil {
		base = l.Env("XDG_" + entry[0] + "_HOME")
	}
	if base == "" {
		base = filepath.Join(l.Home, entry[1])
	}
	if !filepath.IsAbs(base) {
		return "", fmt.Errorf("XDG_%s_HOME must be absolute", entry[0])
	}
	return filepath.Join(base, entry[2]), nil
}
func Read(path string) (value.Map, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	m, e := value.Object(b)
	if e != nil {
		return nil, fmt.Errorf("damaged JSON at %s: %w; retain existing evidence", path, e)
	}
	return m, nil
}
func Atomic(path string, data []byte) error {
	return atomic(path, data, syncDirectory)
}

func atomic(path string, data []byte, syncDir func(string) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".state-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	// The directory may itself have been created just before this write (for
	// example by MkdirTemp). Persist its entry and every ancestor entry too.
	directory, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return err
	}
	directory, err = filepath.Abs(directory)
	if err != nil {
		return err
	}
	return syncAncestors(directory, syncDir)
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	err = dir.Sync()
	closeErr := dir.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func syncAncestors(directory string, syncDir func(string) error) error {
	for {
		if err := syncDir(directory); err != nil {
			return err
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return nil
		}
		directory = parent
	}
}
func Write(path string, v any) error {
	b, e := value.Canonical(v)
	if e != nil {
		return e
	}
	return Atomic(path, append(b, '\n'))
}
func Lock(ctx context.Context, path string) (func(), error) {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return nil, e
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	for {
		e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if e == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		if e != syscall.EWOULDBLOCK && e != syscall.EAGAIN {
			f.Close()
			return nil, e
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// TryLock owns an observation for its full lifetime, including network waits.
// A second observer must fail instead of silently extending an existing window.
func TryLock(path string) (func(), error) {
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return nil, e
	}
	return tryLock(path, os.O_CREATE|os.O_RDWR)
}

// TryReadLockExisting shares a regular lock file with other readers without
// creating state or waiting on an active writer.
func TryReadLockExisting(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("regular lock file required")
	}
	if err == nil {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// TryLockExisting acquires an existing ownership file without creating either
// it or its parent. Observation and continuation must not manufacture history
// for an unknown ID or replace missing ownership evidence.
func TryLockExisting(path string) (func(), error) {
	return tryLock(path, os.O_RDWR)
}

func tryLock(path string, flags int) (func(), error) {
	f, e := os.OpenFile(path, flags, 0600)
	if e != nil {
		return nil, e
	}
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, e
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
}

// LockHeld distinguishes live ownership from permission and filesystem errors.
func LockHeld(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
func Mutate(ctx context.Context, path string, initial value.Map, fn func(value.Map) error) error {
	unlock, e := Lock(ctx, path+".lock")
	if e != nil {
		return e
	}
	defer unlock()
	m, e := Read(path)
	if errors.Is(e, os.ErrNotExist) {
		m = value.Clone(initial).(value.Map)
	} else if e != nil {
		return e
	}
	if e = fn(m); e != nil {
		return e
	}
	return Write(path, m)
}

// ResolveExisting resolves symlinks even if the final suffix does not exist.
func ResolveExisting(path string) (string, error) {
	p, e := filepath.Abs(path)
	if e != nil {
		return "", e
	}
	var tail []string
	for {
		r, e := filepath.EvalSymlinks(p)
		if errors.Is(e, os.ErrNotExist) {
			// A concurrent writer may have created this component during
			// resolution. Re-resolve it once, still rejecting dangling links.
			if _, err := os.Lstat(p); err == nil {
				r, e = filepath.EvalSymlinks(p)
				if e != nil {
					return "", fmt.Errorf("cannot resolve existing path %q: %v", p, e)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
		if e == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				r = filepath.Join(r, tail[i])
			}
			return r, nil
		}
		if !errors.Is(e, os.ErrNotExist) {
			return "", e
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", e
		}
		tail = append(tail, filepath.Base(p))
		p = parent
	}
}
func Outside(path, root string) error {
	p, e := ResolveExisting(path)
	if e != nil {
		return e
	}
	r, e := ResolveExisting(root)
	if e != nil {
		return e
	}
	rel, e := filepath.Rel(r, p)
	if e != nil {
		return e
	}
	if rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("private workflow state must remain outside repositories")
	}
	return nil
}

// DirectoryIdentity identifies the physical directory independently of path spelling.
func DirectoryIdentity(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("edit parent must be a directory")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("directory identity unavailable")
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino), nil
}

// ReadRegular opens without following the final symlink or blocking on a FIFO.
// The descriptor type and bounded read also cover replacement and file growth.
func ReadRegular(path string, limit int64) ([]byte, os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("file must be a bounded regular file")
	}
	// O_NONBLOCK avoids blocking if a regular file is replaced by a FIFO before
	// open; O_NOFOLLOW rejects final symlinks atomically with opening the file.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, 0, errors.New("file must be a bounded regular file")
	}
	previous, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(previous)) > limit {
		return nil, 0, errors.New("file exceeds read limit")
	}
	return previous, info.Mode().Perm(), nil
}

// HashRegular pins a native tool without allocating/copying its entire binary.
// Every call reads current descriptor bytes; there is no global identity cache.
func HashRegular(ctx context.Context, path string, limit int64, inspect func(io.ReaderAt) error) (string, int64, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return "", 0, errors.New("file must be a bounded regular file")
	}
	if inspect != nil {
		if err := inspect(f); err != nil {
			return "", 0, err
		}
	}
	digest := sha256.New()
	buffer := make([]byte, 64<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", total, err
		}
		n, readErr := f.Read(buffer)
		total += int64(n)
		if total > limit {
			return "", total, errors.New("file exceeds hash limit")
		}
		_, _ = digest.Write(buffer[:n])
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return "", total, readErr
		}
	}
	after, err := f.Stat()
	current, pathErr := os.Lstat(path)
	if err != nil || pathErr != nil || !os.SameFile(info, current) || info.Size() != after.Size() || info.Mode() != after.Mode() || !info.ModTime().Equal(after.ModTime()) || current.Size() != after.Size() || current.Mode() != after.Mode() || !current.ModTime().Equal(after.ModTime()) || total != after.Size() {
		return "", total, errors.New("file changed during hashing")
	}
	return hex.EncodeToString(digest.Sum(nil)), total, nil
}

// IsNotDirectory distinguishes a blocked future descendant from ordinary
// nonexistence. Callers must prove its exact regular-file ancestor separately.
func IsNotDirectory(err error) bool { return errors.Is(err, syscall.ENOTDIR) }

// RegularIdentity pins an already observed ordinary file without following a
// replacement pathname. It conveys physical evidence, never write authority.
func RegularIdentity(info os.FileInfo) (string, error) {
	if info == nil || !info.Mode().IsRegular() {
		return "", errors.New("regular file identity unavailable")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("regular file identity unavailable")
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino), nil
}

// RemoveEmptyDirectory cannot unlink a regular file substituted at the final
// endpoint. The controller owns current parent/inode and empty-inventory checks.
func RemoveEmptyDirectory(path string) error { return syscall.Rmdir(path) }

// TryLockRegularFile holds the supplied inode until its descriptor is closed.
// It never creates or replaces a path and exposes no process syscall capability.
func TryLockRegularFile(f *os.File) error {
	info, e := f.Stat()
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() {
		return errors.New("regular file required for inode lock")
	}
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// OpenLockedRegular opens an existing non-symlink inode and locks it without
// waiting. Callers must compare its identity/content with their retained proof.
func OpenLockedRegular(path string) (*os.File, error) {
	f, e := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return nil, e
	}
	if e = TryLockRegularFile(f); e != nil {
		_ = f.Close()
		return nil, e
	}
	return f, nil
}

// RemoveFile durably removes an existing private state file.
func RemoveFile(path string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

// LegacyRoot retains the original case-sensitive private iteration address.
func (l Locations) LegacyRoot(repository string) (string, error) {
	parts := strings.Split(repository, "/")
	if len(parts) != 3 {
		return "", errors.New("expected host/owner/repository")
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.Trim(part, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") != "" {
			return "", errors.New("invalid repository address")
		}
	}
	root, err := l.Path("legacy_runs")
	if err != nil {
		return "", err
	}
	return PrivateRoot(filepath.Join(root, repository), "")
}
