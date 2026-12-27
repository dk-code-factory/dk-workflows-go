package gitstate

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func commitIndexOwner(index, id string) string { return index + ".dk-workflows-" + id + ".lock" }
func syncCommitLockDirectory(path string) error {
	f, e := os.Open(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer f.Close()
	return f.Sync()
}
func removeSameCommitFile(f *os.File, path string) error {
	original, e := f.Stat()
	if e != nil {
		return e
	}
	current, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	if !current.Mode().IsRegular() || !os.SameFile(original, current) {
		return errors.New("commit lock identity changed; preserve foreign lock")
	}
	return os.Remove(path)
}

// Publish a fully written private inode before linking it to Git's O_EXCL lock
// name. The durable hard link proves ownership even if the process dies before
// the applying journal write. Its flock distinguishes a dead writer from a live
// one without relying on PID reuse or deleting arbitrary Git locks.
func (w *Workspace) createCommitIndexLock(index string, p CommitPlan, post []byte, fault func(string) error) (lock *os.File, err error) {
	f, e := os.CreateTemp(filepath.Dir(index), ".dk-commit-lock-")
	if e != nil {
		return nil, e
	}
	defer os.Remove(f.Name())
	owner := commitIndexOwner(index, p.ID)
	var owned, linked bool
	defer func() {
		if err != nil {
			if linked {
				err = errors.Join(err, cleanupCommitIndexLock(f, index, p))
			} else if owned {
				// A competing Git writer may already hold index.lock.
				// Retire only the unchanged private ownership link.
				cleanupErr := verifyCommitIndexInode(f, p)
				if cleanupErr == nil {
					cleanupErr = removeSameCommitFile(f, owner)
				}
				err = errors.Join(err, cleanupErr)
			}
			_ = f.Close()
		}
	}()
	if e = storage.TryLockRegularFile(f); e != nil {
		return nil, e
	}
	if e = f.Chmod(os.FileMode(p.IndexMode)); e != nil {
		return nil, e
	}
	if _, e = f.Write(post); e != nil {
		return nil, e
	}
	if e = f.Sync(); e != nil {
		return nil, e
	}
	if e = os.Link(f.Name(), owner); e != nil {
		return nil, e
	}
	owned = true
	if e = os.Remove(f.Name()); e != nil {
		return nil, e
	}
	if e = syncCommitLockDirectory(owner); e != nil {
		return nil, e
	}
	if fault != nil {
		if e = fault("before-index-lock"); e != nil {
			return nil, e
		}
	}
	if e = os.Link(owner, index+".lock"); e != nil {
		return nil, e
	}
	linked = true
	if e = syncCommitLockDirectory(index); e != nil {
		return nil, e
	}
	return f, nil
}

// Called only after proving the exact original preimage or completed postimage.
// A missing ownership link, changed inode/content/mode, or held flock cannot
// authorize removing a native index.lock.
func (w *Workspace) retireCommitIndexLock(ctx context.Context, index string, p CommitPlan) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	owner := commitIndexOwner(index, p.ID)
	f, e := storage.OpenLockedRegular(owner)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return e
	}
	defer f.Close()
	original, e := f.Stat()
	if e != nil {
		return e
	}
	if !original.Mode().IsRegular() || uint32(original.Mode().Perm()) != p.IndexMode || original.Size() > 16<<20 {
		return errors.New("commit lock ownership bytes/mode changed")
	}
	raw, e := io.ReadAll(io.LimitReader(f, (16<<20)+1))
	if e != nil || value.Hash(raw) != p.IndexAfter {
		return errors.New("commit lock ownership content changed")
	}
	if e = removeSameCommitFile(f, index+".lock"); e != nil {
		return e
	}
	if e = removeSameCommitFile(f, owner); e != nil {
		return e
	}
	return syncCommitLockDirectory(index)
}

func verifyCommitIndexInode(f *os.File, p CommitPlan) error {
	info, e := f.Stat()
	if e != nil {
		return e
	}
	if !info.Mode().IsRegular() || uint32(info.Mode().Perm()) != p.IndexMode || info.Size() > 16<<20 {
		return errors.New("active commit lock mode or identity changed")
	}
	raw, e := io.ReadAll(io.NewSectionReader(f, 0, (16<<20)+1))
	if e != nil || value.Hash(raw) != p.IndexAfter {
		return errors.New("active commit lock bytes changed")
	}
	return nil
}
func verifyCommitIndexLock(f *os.File, index string, p CommitPlan) error {
	if e := verifyCommitIndexInode(f, p); e != nil {
		return e
	}
	original, e := f.Stat()
	if e != nil {
		return e
	}
	current, e := os.Lstat(index + ".lock")
	if e != nil {
		return e
	}
	if !current.Mode().IsRegular() || !os.SameFile(original, current) {
		return errors.New("active native index lock was replaced")
	}
	return nil
}
func cleanupCommitIndexLock(f *os.File, index string, p CommitPlan) error {
	if e := verifyCommitIndexInode(f, p); e != nil {
		return e
	}
	if e := removeSameCommitFile(f, index+".lock"); e != nil {
		return e
	}
	return removeSameCommitFile(f, commitIndexOwner(index, p.ID))
}
