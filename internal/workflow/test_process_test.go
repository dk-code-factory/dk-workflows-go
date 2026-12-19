package workflow

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/testprocess"
)

func runInTestProcess(t *testing.T) bool {
	t.Helper()
	return testprocess.Run(t, func(ctx context.Context, args, env []string) ([]byte, error) {
		executable, err := os.Executable()
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(ctx, executable, args...)
		cmd.Env = env
		cmd.WaitDelay = time.Second
		return cmd.CombinedOutput()
	})
}

// Environment-sensitive components run concurrently in separate test processes.
// Only the child changes process-wide settings; its parent owns the parallel slot.
func runParallelComponentProcess(t *testing.T) bool {
	t.Helper()
	if !testprocess.IsChild() {
		t.Parallel()
	}
	return runInTestProcess(t)
}
