package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"hash"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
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
	if err := installationRead(ctx, &command.Env, directory, args); err != nil {
		return nil, err
	}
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
func ControllerPush(ctx context.Context, directory, remote, commit, ref, expected string) (value.Map, error) {
	return controllerPush(ctx, directory, remote, commit, ref, expected, false)
}

// ControllerCreateBranch uses an explicit absent-ref lease. It is admitted only
// for the original first publication, never to recreate an observed deletion.
func ControllerCreateBranch(ctx context.Context, directory, remote, commit, ref string) (value.Map, error) {
	return controllerPush(ctx, directory, remote, commit, ref, "", true)
}

func controllerPush(ctx context.Context, directory, remote, commit, ref, expected string, absent bool) (value.Map, error) {
	validOID := regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	if !validOID.MatchString(commit) || strings.Trim(commit, "0") == "" || !strings.HasPrefix(ref, "refs/heads/") || (!absent && (!validOID.MatchString(expected) || len(commit) != len(expected) || strings.Trim(expected, "0") == "")) || (absent && expected != "") {
		return nil, errors.New("existing-ref push requires exact valid expected and descendant commit identities")
	}
	if _, err := ControllerGit(ctx, directory, "", nil, "check-ref-format", ref); err != nil {
		return nil, err
	}
	if !absent {
		if _, err := ControllerGit(ctx, directory, "", nil, "merge-base", "--is-ancestor", expected, commit); err != nil {
			return nil, errors.New("controller push would replace expected ancestry")
		}
	}
	argv := []string{"-C", directory, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "push", "--porcelain", "--force-with-lease=" + ref + ":" + expected, remote, commit + ":" + ref}
	command := exec.CommandContext(ctx, "git", argv...)
	if err := installationGit(ctx, &command.Env, directory, remote, true); err != nil {
		return nil, err
	}
	stdout, stderr := &controllerGitOutput{digest: sha256.New()}, &controllerGitOutput{digest: sha256.New()}
	command.Stdout, command.Stderr = stdout, stderr
	receipt := value.Map{"controller_push_version": 1, "executable": "git", "argv": argv, "directory": directory, "started_at": time.Now().UTC().Format(time.RFC3339Nano)}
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

// ControllerPushRejected proves only an exact, complete native stale-lease
// rejection. Missing, legacy, newer, changed or partial observations remain
// uncertain. Exit status alone never establishes non-application.
func controllerPushEvidence(receipt value.Map, directory, remote, commit, ref, expected string, exitCode int) ([]byte, bool) {
	if !value.Equal(receipt["controller_push_version"], 1) || receipt["executable"] != "git" || receipt["directory"] != directory || receipt["state"] != "terminal" || !value.Equal(receipt["exit_code"], exitCode) || (exitCode == 0 && receipt["error"] != nil) || (exitCode > 0 && receipt["error"] != fmt.Sprintf("exit status %d", exitCode)) || (value.Int(receipt["pid"]) <= 0 || !value.Equal(receipt["pid"], value.Int(receipt["pid"]))) {
		return nil, false
	}
	known := map[string]bool{}
	for _, key := range []string{"controller_push_version", "executable", "argv", "directory", "started_at", "ended_at", "state", "pid", "exit_code", "error"} {
		known[key] = true
	}
	for _, field := range []string{"output", "stderr"} {
		for _, suffix := range []string{"", "_base64", "_retained_bytes", "_retained_sha256", "_presentation_replaced", "_presentation_truncated", "_bytes", "_sha256", "_truncated"} {
			known[field+suffix] = true
		}
	}
	for key := range receipt {
		if !known[key] {
			return nil, false
		}
	}
	start, e := time.Parse(time.RFC3339Nano, value.String(receipt["started_at"]))
	end, e2 := time.Parse(time.RFC3339Nano, value.String(receipt["ended_at"]))
	if e != nil || e2 != nil || end.Before(start) {
		return nil, false
	}
	argv := []string{"-C", directory, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "push", "--porcelain", "--force-with-lease=" + ref + ":" + expected, remote, commit + ":" + ref}
	if !value.Equal(receipt["argv"], argv) {
		return nil, false
	}
	if _, err := projectReceipt(receipt); err != nil {
		return nil, false
	}
	var output []byte
	for _, field := range []string{"output", "stderr"} {
		raw, err := base64.StdEncoding.Strict().DecodeString(value.String(receipt[field+"_base64"]))
		if err != nil || receipt[field+"_truncated"] != false || !value.Equal(receipt[field+"_bytes"], len(raw)) || receipt[field+"_sha256"] != value.Hash(raw) {
			return nil, false
		}
		if field == "output" {
			output = raw
		}
	}
	return output, true
}
func ControllerPushRejected(receipt value.Map, directory, remote, commit, ref, expected string) bool {
	output, ok := controllerPushEvidence(receipt, directory, remote, commit, ref, expected, 1)
	if !ok {
		return false
	}
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	return len(lines) == 3 && strings.HasPrefix(lines[0], "To ") && len(lines[0]) > 3 && lines[1] == "!\t"+commit+":"+ref+"\t[rejected] (stale info)" && lines[2] == "Done"
}

// ControllerPushApplied recognizes a complete original native success, even if
// another writer subsequently replaces the branch. Unknown/partial receipts do
// not authorize foreign adoption or a fresh send.
func ControllerPushApplied(receipt value.Map, directory, remote, commit, ref, expected string) bool {
	output, ok := controllerPushEvidence(receipt, directory, remote, commit, ref, expected, 0)
	if !ok {
		return false
	}
	lines := strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "To ") || lines[2] != "Done" {
		return false
	}
	parts := strings.Split(lines[1], "\t")
	if len(parts) != 3 || parts[1] != commit+":"+ref {
		return false
	}
	if expected == "" {
		return parts[0] == "*" && parts[2] == "[new branch]"
	}
	return parts[0] == " " && strings.Contains(parts[2], "..") && !strings.Contains(parts[2], "...")
}

// ControllerCommitTree constructs one immutable commit with its exact original
// author identity. Git syntax/header injection is rejected before execution.
func ControllerCommitTree(ctx context.Context, directory, tree, parent, message string, author value.Map) (string, error) {
	name, email, date := value.String(author["name"]), value.String(author["email"]), value.String(author["date"])
	for _, s := range []string{name, email, date} {
		if !value.Text(s) || strings.ContainsAny(s, "\x00\r\n<>") {
			return "", errors.New("invalid exact commit author identity")
		}
	}
	if _, err := time.Parse(time.RFC3339, date); err != nil {
		return "", err
	}
	command := exec.CommandContext(ctx, "git", "-C", directory, "--no-replace-objects", "-c", "core.hooksPath=/dev/null", "commit-tree", tree, "-p", parent)
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_NAME=dk-workflows", "GIT_COMMITTER_EMAIL=commits@dk-workflows.invalid", "GIT_COMMITTER_DATE="+date)
	command.Stdin = strings.NewReader(message)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	raw, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("commit-tree: %w: %s", err, stderr.String())
	}
	id := strings.TrimSpace(string(raw))
	if !regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`).MatchString(id) {
		return "", errors.New("invalid commit object result")
	}
	return id, nil
}
