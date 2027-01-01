package storage

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// These roots are disjoint. legacy_runs includes completion prompts.
var domains = []string{"tasks", "config", "operations", "ci", "policies", "legacy_runs"}

// Backup requires the service and all interactive clients to be stopped.
// The manifest is the completion marker. The returned digest belongs in an
// independent trusted store, never alongside the backup as the sole copy.
func (l Locations) Backup(ctx context.Context, dest string) (string, error) {
	paths := map[string]string{}
	for _, domain := range domains {
		path, err := l.Path(domain)
		if err != nil {
			return "", err
		}
		if err = Outside(dest, path); err != nil {
			return "", err
		}
		paths[domain] = path
	}
	lock := filepath.Join(paths["tasks"], "service", "daemon.lock")
	release, err := TryLockExisting(lock)
	if err != nil {
		return "", errors.Join(err, errors.New("stop daemon before backing up a previously started service"))
	}
	defer release()
	if err = privateDestination(dest); err != nil {
		return "", err
	}
	manifest := value.Map{"schema": 1, "roots": value.Clone(paths)}
	for _, domain := range domains {
		src := paths[domain]
		if _, err = os.Lstat(src); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return "", err
		}
		files, e := snapshotTree(ctx, src, filepath.Join(dest, domain))
		if e != nil {
			return "", e
		}
		manifest[domain] = files
	}
	for _, domain := range domains {
		src := paths[domain]
		if manifest[domain] == nil {
			if _, e := os.Lstat(src); !errors.Is(e, os.ErrNotExist) {
				return "", errors.New("state appeared during backup")
			}
			continue
		}
		files, e := snapshotTree(ctx, src, "")
		if e != nil || !value.Equal(files, manifest[domain]) {
			return "", errors.Join(e, errors.New("source changed during backup"))
		}
	}
	if err = Write(filepath.Join(dest, "manifest.json"), manifest); err != nil {
		return "", err
	}
	return value.MustDigest(manifest), nil
}

func privateDestination(dest string) error {
	if !filepath.IsAbs(dest) || filepath.Clean(dest) != dest {
		return errors.New("new absolute destination required")
	}
	resolved, err := ResolveExisting(dest)
	if err != nil || resolved != dest {
		return errors.New("canonical destination required")
	}
	for dir := filepath.Dir(dest); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, e := os.Lstat(filepath.Join(dir, ".git")); !os.IsNotExist(e) {
			return errors.New("backup and restore require a private path outside checkouts")
		}
	}
	return os.Mkdir(dest, 0700)
}

// Restore creates a new, offline staging home. Absolute evidence links are
// preserved. The operator must mount the staged domains at the original roots.
func Restore(ctx context.Context, src, dest, digest string) (value.Map, error) {
	if !filepath.IsAbs(src) || digest == "" {
		return nil, errors.New("absolute backup location and trusted digest required")
	}
	if err := Outside(dest, src); err != nil {
		return nil, err
	}
	raw, _, err := ReadRegular(filepath.Join(src, "manifest.json"), 128<<20)
	if err != nil {
		return nil, err
	}
	m, err := value.Object(raw)
	if err != nil || !value.Equal(m["schema"], 1) || m["tasks"] == nil || value.MustDigest(m) != digest {
		return nil, errors.New("backup manifest verification failed")
	}
	for _, domain := range domains {
		if m[domain] == nil {
			continue
		}
		files, e := snapshotTree(ctx, filepath.Join(src, domain), "")
		if e != nil || !value.Equal(files, m[domain]) {
			return nil, errors.Join(e, errors.New("backup file evidence changed"))
		}
	}
	if err = privateDestination(dest); err != nil {
		return nil, err
	}
	stage := Locations{Home: dest}
	for _, domain := range domains {
		if m[domain] == nil {
			continue
		}
		target, e := stage.Path(domain)
		if e != nil {
			return nil, e
		}
		files, e := snapshotTree(ctx, filepath.Join(src, domain), target)
		if e != nil || !value.Equal(files, m[domain]) {
			return nil, errors.Join(e, errors.New("restore verification failed, quarantine staging directory"))
		}
	}
	return value.Obj(m["roots"]), nil
}

func snapshotTree(ctx context.Context, src, dest string) (value.Map, error) {
	result := value.Map{}
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		name, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		target := filepath.Join(dest, name)
		if info.IsDir() {
			result[name] = "directory"
			if dest != "" {
				return os.MkdirAll(target, 0700)
			}
			return nil
		}
		if name == "." || !info.Mode().IsRegular() {
			return errors.New("snapshot requires plain directories and regular files")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		opened, err := f.Stat()
		if err != nil || !os.SameFile(info, opened) {
			return errors.New("source replaced during snapshot")
		}
		h := sha256.New()
		var writer io.Writer = h
		var output *os.File
		mode := 0600 | info.Mode().Perm()&0100
		if dest != "" {
			output, err = os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return err
			}
			defer output.Close()
			writer = io.MultiWriter(h, output)
		}
		size, err := io.Copy(writer, f)
		if err != nil || size != info.Size() {
			return errors.Join(err, errors.New("incomplete snapshot file"))
		}
		result[name] = fmt.Sprintf("%o:%d:%x", mode, size, h.Sum(nil))
		if dest != "" {
			if err = output.Sync(); err != nil {
				return err
			}
			return syncDirectory(filepath.Dir(target))
		}
		return nil
	})
	return result, err
}
