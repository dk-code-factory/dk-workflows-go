package workflow

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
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
