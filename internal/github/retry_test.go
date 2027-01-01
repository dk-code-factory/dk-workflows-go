package github

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/testprocess"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestNativeReadRetry(t *testing.T) {
	if !testprocess.IsChild() {
		t.Parallel()
	}
	if runInTestProcess(t) {
		return
	}
	dir := recordedNativeFixture(t)
	c := CLI{Directory: dir, Host: "github.com"}
	for _, row := range []struct {
		name, method, path, diagnostic string
		body                           value.Map
		attempts                       int
	}{
		{"rest", "GET", "repos/o/r", "gh: HTTP 502", nil, 2},
		{"query", "POST", "graphql", "TLS handshake timeout", value.Map{"query": "query X {viewer{login}}"}, 2},
		{"binary", "GET", "repos/o/r/actions/jobs/1/logs", "unexpected EOF", nil, 2},
		{"tail", "GET", "repos/o/r/actions/jobs/1/logs", "connection refused", nil, 2},
		{"auth", "GET", "user", "HTTP 401 connection refused", nil, 1},
		{"limited", "GET", "user", "HTTP 429 HTTP 503", nil, 1},
		{"missing", "GET", "repos/o/r/issues/comments/1", "gh: Not Found (HTTP 404)", nil, 1},
		{"invalid", "GET", "user", "not found", nil, 1},
		{"post", "POST", "repos/o/r/issues", "HTTP 502 private output", value.Map{}, 1},
		{"mutation", "POST", "graphql", "connection reset", value.Map{"query": "query X {viewer{login}} mutation Y { update }"}, 1},
		{"recorded", "POST", "repos/o/r/pulls", "HTTP 500", value.Map{}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(dir, row.name)
			t.Setenv("DK_GH_RETRY_COUNT", path)
			t.Setenv("DK_GH_FIRST_ERROR", row.diagnostic)
			var err error
			switch row.name {
			case "binary":
				var raw []byte
				raw, _, err = c.CIResource(t.Context(), row.path, 1024)
				if len(raw) == 0 || raw[0] != '{' {
					t.Fatal(string(raw), err)
				}
			case "tail":
				var tail CIJobLogTail
				tail, err = c.CIJobLogTail(t.Context(), row.path, 1024)
				if len(tail.Bytes) == 0 || tail.Bytes[0] != '{' || tail.SHA256 != value.Hash(tail.Bytes) {
					t.Fatal(tail, err)
				}
			case "recorded":
				retained := 0
				_, err = c.CallRecorded(t.Context(), row.method, row.path, row.body, func(value.Map) error { retained++; return nil })
				if retained != 1 {
					t.Fatal(retained)
				}
			default:
				_, err = c.Call(t.Context(), row.method, row.path, row.body)
			}
			if row.name == "post" && (NativeHTTPStatus(err) != 502 || strings.Contains(err.Error(), "private output")) {
				t.Fatal(err)
			}
			if errors.Is(err, ErrAccessDenied) != (row.name == "auth") {
				t.Fatal("unexpected denial classification", err)
			}
			if errors.Is(err, ErrNotFound) != (row.name == "missing") {
				t.Fatal("unexpected not-found classification", err)
			}
			data, e := os.ReadFile(path)
			if e != nil || len(data) != row.attempts || (err == nil) != (row.attempts == 2) {
				t.Fatal(e, err, len(data))
			}
		})
	}
}
func TestRetryReadDeadline(t *testing.T) {
	t.Parallel()
	calls := 0
	var deadline time.Time
	read := func(ctx context.Context) (int, error) {
		d, ok := ctx.Deadline()
		if !ok || calls > 0 && !d.Equal(deadline) {
			t.Fatal("deadline changed")
		}
		deadline = d
		calls++
		return 0, &transientRead{errors.New("temporary")}
	}
	if _, err := retryRead(t.Context(), read); err == nil || calls != 3 {
		t.Fatal(err, calls)
	}
	calls = 0
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := retryRead(ctx, read); err == nil || calls != 1 {
		t.Fatal(err, calls)
	}
	cancel()
	if _, err := retryRead(ctx, read); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatal(err, calls)
	}
}
