// Package testprocess isolates tests that change process-wide settings.
package testprocess

import (
	"context"
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

const fixture = "DK_WORKFLOWS_TEST_PROCESS"

// IsChild reports whether this test binary was started for an isolated fixture.
func IsChild() bool {
	return os.Getenv(fixture) != ""
}

// Run executes the selected test or leaf subtest in the same test binary. The
// caller returns when Run returns true and executes the fixture when it is false.
func Run(t *testing.T, run func(context.Context, []string, []string) ([]byte, error)) bool {
	t.Helper()
	name := t.Name()
	if os.Getenv(fixture) == name {
		return false
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	ctx := context.Background()
	timeout := "0s"
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
		timeout = time.Until(deadline).String()
	}
	args := []string{"-test.run=" + strings.Join(parts, "/"), "-test.timeout=" + timeout, "-test.v"}
	if testing.Short() {
		args = append(args, "-test.short")
	}
	if coverage := flag.Lookup("test.gocoverdir"); coverage != nil && coverage.Value.String() != "" {
		args = append(args, "-test.gocoverdir="+coverage.Value.String())
	}
	env := append(os.Environ(), fixture+"="+name, "GORACE="+os.Getenv("GORACE")+" atexit_sleep_ms=0")
	output, err := run(ctx, args, env)
	if err != nil {
		t.Fatalf("isolated fixture: %v\n%s", err, output)
	}
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "--- PASS: "+name+" (") {
			t.Logf("isolated fixture output:\n%s", output)
			return true
		}
		if strings.HasPrefix(line, "--- SKIP: "+name+" (") {
			t.Skipf("isolated fixture skipped:\n%s", output)
		}
	}
	t.Fatalf("isolated fixture did not report completion:\n%s", output)
	return true
}
