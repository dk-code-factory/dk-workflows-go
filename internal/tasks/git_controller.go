package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"hash"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// ControllerGit is the Go-owned Git boundary for integration object plumbing.
// index, when supplied, is a private temporary index, never the checkout index.
// It is not registered as a model/project tool. Returned stdout survives a Git
// conflict exit so the controller can retain original merge-tree evidence.
func ControllerGit(ctx context.Context, directory, index string, input []byte, args ...string) ([]byte, error) {
	if len(args) == 0 {
		return nil, errors.New("controller Git operation required")
	}
	if index != "" && !filepath.IsAbs(index) {
		return nil, errors.New("absolute private index required")
	}
	command := exec.CommandContext(ctx, "git", append([]string{"-C", directory, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "merge.renormalize=false", "-c", "user.name=dk-workflows integration", "-c", "user.email=integration@dk-workflows.invalid"}, args...)...)
	command.Env = os.Environ()
	if index != "" {
		command.Env = append(command.Env, "GIT_INDEX_FILE="+index)
	}
	command.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		err = fmt.Errorf("controller Git %s: %w: %s", args[0], err, stderr.String())
	}
	return output, err
}

type controllerGitOutput struct {
	prefix []byte
	count  int64
	digest hash.Hash
}

func (b *controllerGitOutput) Write(data []byte) (int, error) {
	b.count += int64(len(data))
	_, _ = b.digest.Write(data)
	remaining := (64 << 10) - len(b.prefix)
	if remaining > len(data) {
		remaining = len(data)
	}
	if remaining > 0 {
		b.prefix = append(b.prefix, data[:remaining]...)
	}
	return len(data), nil
}

// ControllerPush retains bounded byte-accurate native execution evidence. The
// publication journal persists intent before this function can be reached.
func ControllerPush(ctx context.Context, directory, remote, commit, ref string) (value.Map, error) {
	argv := []string{"-C", directory, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "push", "--porcelain", remote, commit + ":" + ref}
	command := exec.CommandContext(ctx, "git", argv...)
	stdout, stderr := &controllerGitOutput{digest: sha256.New()}, &controllerGitOutput{digest: sha256.New()}
	command.Stdout, command.Stderr = stdout, stderr
	receipt := value.Map{"executable": "git", "argv": argv, "directory": directory, "started_at": time.Now().UTC().Format(time.RFC3339Nano)}
	err := command.Run()
	receipt["ended_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	receipt["state"] = "not-started"
	if command.ProcessState != nil {
		receipt["pid"] = command.Process.Pid
		receipt["exit_code"] = command.ProcessState.ExitCode()
		receipt["state"] = "terminal"
	}
	for field, output := range map[string]*controllerGitOutput{"output": stdout, "stderr": stderr} {
		_ = RetainProjectOutput(receipt, field, output.prefix)
		receipt[field+"_bytes"] = output.count
		receipt[field+"_sha256"] = hex.EncodeToString(output.digest.Sum(nil))
		receipt[field+"_truncated"] = output.count > int64(len(output.prefix))
	}
	if err != nil {
		receipt["error"] = err.Error()
	}
	return receipt, err
}
