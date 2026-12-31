package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Commit only the reserved request. A retry repairs a lost Git receipt even
// when the working file already contains the exact requested update.
func saveUpgrade(ctx context.Context, dir string, row value.Map, event string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("configuration history must be a private directory")
	}
	info, err = os.Lstat(filepath.Join(dir, ".git"))
	if errors.Is(err, os.ErrNotExist) {
		if _, err = configlayout.PrivateGit(ctx, dir, "init", "--quiet"); err != nil {
			return err
		}
	} else if err != nil || !info.IsDir() {
		return errors.New("invalid private configuration repository")
	}
	remote, err := configlayout.PrivateGit(ctx, dir, "remote")
	if err != nil {
		return err
	}
	if remote != "" {
		return errors.New("private configuration history must have no remote")
	}
	name := value.String(row["id"]) + ".json"
	path := filepath.Join(dir, name)
	delete(row, "go_digest")
	row["go_digest"] = value.MustDigest(row)
	current, err := storage.Read(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !value.Equal(current, row) {
		if err = storage.Write(path, row); err != nil {
			return err
		}
	}
	if _, err = configlayout.PrivateGit(ctx, dir, "add", "--", name); err != nil {
		return err
	}
	staged, err := configlayout.PrivateGit(ctx, dir, "diff", "--cached", "--name-only", "--", name)
	if err != nil || staged == "" {
		return err
	}
	_, err = configlayout.PrivateGit(ctx, dir, "commit", "--quiet", "--only", "-m", name+" "+event, "--", name)
	return err
}
