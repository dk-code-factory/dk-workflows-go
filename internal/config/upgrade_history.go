package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func verifyUpgrade(row value.Map) error {
	body := value.Merge(row, value.Map{})
	delete(body, "go_digest")
	if row["go_digest"] != value.MustDigest(body) {
		return errors.New("damaged configuration upgrade evidence")
	}
	return nil
}

func privateGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "commit.gpgsign=false", "-c", "user.name=dk-workflows configuration", "-c", "user.email=configuration@localhost"}, args...)...)
	for _, item := range os.Environ() {
		if !strings.HasPrefix(item, "GIT_") {
			cmd.Env = append(cmd.Env, item)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	result, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("private configuration history %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(result)), nil
}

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
		if _, err = privateGit(ctx, dir, "init", "--quiet"); err != nil {
			return err
		}
	} else if err != nil || !info.IsDir() {
		return errors.New("invalid private configuration repository")
	}
	remote, err := privateGit(ctx, dir, "remote")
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
	if _, err = privateGit(ctx, dir, "add", "--", name); err != nil {
		return err
	}
	staged, err := privateGit(ctx, dir, "diff", "--cached", "--name-only", "--", name)
	if err != nil || staged == "" {
		return err
	}
	_, err = privateGit(ctx, dir, "commit", "--quiet", "--only", "-m", name+" "+event, "--", name)
	return err
}
