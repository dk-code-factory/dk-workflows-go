package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// IntegrationStatus is a read failure with a verified native HTTP status.
// Status zero means the CLI could not establish an HTTP response.
type IntegrationStatus struct {
	Code        int
	RateLimited bool
}

func (s *IntegrationStatus) Error() string {
	return fmt.Sprintf("GitHub integration read failed (status %d)", s.Code)
}

// ReadIntegration is a bounded version of the native gh read used for connector
// preflight. The caller constructs the read route from a typed source identity.
func (c CLI) ReadIntegration(ctx context.Context, path string) (any, error) {
	return retryRead(ctx, func(call context.Context) (any, error) { return c.integrationAttempt(call, path) })
}
func (c CLI) integrationAttempt(ctx context.Context, path string) (any, error) {
	if c.Host == "" || strings.ContainsAny(c.Host, "/\x00\r\n") || strings.ContainsAny(path, "\x00\r\n") || strings.HasPrefix(path, "-") {
		return nil, errors.New("invalid GitHub read route")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &nativeAPIOutput{limit: 256 << 10, stop: cancel}
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", c.Host, "--method", http.MethodGet, "--include", path)
	env, actor, authErr := c.appEnvironment(ctx, "GET", path)
	if actor != nil {
		authErr = errors.New("unsupported installation identity route")
	}
	if authErr != nil {
		return nil, authErr
	}
	cmd.Env = env
	cmd.Dir, cmd.Stdout = c.Directory, out
	stderr := &nativeAPIOutput{limit: nativeAPIDisplayBytes}
	cmd.Stderr = stderr
	err := cmd.Run()
	if out.count > int64(out.limit) {
		return nil, errors.New("GitHub integration response exceeds bound")
	}
	// gh uses CRLF or LF depending on its transport/version. Only the header
	// prefix is normalized; the structured body remains exactly as returned.
	head, body, ok := bytes.Cut(out.prefix, []byte("\r\n\r\n"))
	if !ok {
		head, body, ok = bytes.Cut(out.prefix, []byte("\n\n"))
	}
	if !ok {
		if err != nil {
			return nil, readFailure(&IntegrationStatus{}, stderr)
		}
		return nil, &IntegrationStatus{}
	}
	line, headers, _ := strings.Cut(string(head), "\n")
	fields := strings.Fields(line)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return nil, &IntegrationStatus{}
	}
	code, parseErr := strconv.Atoi(fields[1])
	if parseErr != nil {
		return nil, &IntegrationStatus{}
	}
	if err != nil || code < 200 || code >= 300 {
		lower := strings.ToLower(strings.ReplaceAll(headers, "\r", ""))
		limited := code == 429 || strings.Contains(lower, "x-ratelimit-remaining: 0\n") ||
			strings.HasSuffix(lower, "x-ratelimit-remaining: 0") || strings.Contains("\n"+lower, "\nretry-after:")
		failure := &IntegrationStatus{Code: code, RateLimited: limited}
		if code >= 500 && code < 600 && !limited && !permanent.Match(stderr.prefix) {
			return nil, &transientRead{failure}
		}
		return nil, failure
	}
	return value.Decode(body)
}
