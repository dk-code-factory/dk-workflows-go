package storage

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// OutsideCheckout protects the full worktree and common Git directory even
// for a nested working directory, linked worktree or bare repository.
func OutsideCheckout(path, dir string) error {
	if err := Outside(path, dir); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	resolve := func(flag string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--path-format=absolute", flag)
		cmd.Env = []string{"LC_ALL=C"}
		for _, v := range os.Environ() {
			if !strings.HasPrefix(v, "GIT_") && !strings.HasPrefix(v, "LC_ALL=") {
				cmd.Env = append(cmd.Env, v)
			}
		}
		var diagnostic bytes.Buffer
		cmd.Stderr = &diagnostic
		data, err := cmd.Output()
		if err != nil {
			if strings.HasPrefix(diagnostic.String(), "fatal: not a git repository") {
				return "", nil
			}
			return "", errors.New("cannot determine checkout boundaries")
		}
		return strings.TrimSuffix(string(data), "\n"), nil
	}
	common, err := resolve("--git-common-dir")
	if err != nil || common == "" {
		return err
	}
	if !filepath.IsAbs(common) {
		return errors.New("absolute common Git directory required")
	}
	if err := Outside(path, common); err != nil {
		return err
	}
	bare, err := resolve("--is-bare-repository")
	if err != nil || bare == "true" {
		return err
	}
	root, err := resolve("--show-toplevel")
	if err != nil || bare != "false" || !filepath.IsAbs(root) {
		return errors.New("checkout root unavailable")
	}
	return Outside(path, root)
}

// PrivateRoot checks the resolved destination independently of the caller's
// working directory. A different checkout, a linked worktree's gitfile and a
// bare repository all exclude their descendants from private state.
func PrivateRoot(path, checkout string) (string, error) {
	resolved, err := ResolveExisting(path)
	if err != nil {
		return "", err
	}
	if checkout != "" {
		if err = Outside(resolved, checkout); err != nil {
			return "", err
		}
	}
	for dir := resolved; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err = os.Lstat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
			return "", errors.New("private state must stay outside Git checkouts")
		}
		if _, err = os.Lstat(filepath.Join(dir, "HEAD")); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return "", err
		}
		for _, marker := range []string{"objects", "commondir"} {
			if _, err = os.Lstat(filepath.Join(dir, marker)); !os.IsNotExist(err) {
				return "", errors.New("private state must stay outside Git metadata")
			}
		}
	}
	return resolved, nil
}
