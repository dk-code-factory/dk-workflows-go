package workflow

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"testing"
)

func TestMain(m *testing.M) {
	// Race instrumentation makes concurrent Git and SDK fixtures expensive.
	// Match Linux race CI on larger hosts. M.Run parses explicit -parallel
	// arguments afterward, so callers can still choose another value.
	if raceProfile && runtime.GOMAXPROCS(0) > 8 {
		if err := flag.Set("test.parallel", "8"); err != nil {
			panic(err)
		}
	}
	os.Exit(runWithPrivateState(m))
}

func runWithPrivateState(m *testing.M) int {
	// Set the default state root before any parallel tests start. Each test
	// writes in its own temporary checkout, so edit-lock identities are distinct.
	// Subprocess helpers inherit this root to contend on the same edit locks.
	const marker = "DK_WORKFLOWS_TEST_STATE_HOME"
	if os.Getenv(marker) != "" {
		return m.Run()
	}
	root, err := os.MkdirTemp("", "dk-workflows-test-state-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(root)
	for _, name := range []string{"XDG_STATE_HOME", marker} {
		if err := os.Setenv(name, root); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return m.Run()
}
