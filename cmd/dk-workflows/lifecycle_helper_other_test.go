//go:build !linux && !darwin

package main

import "os/exec"

// Other hosts retain direct-process cancellation and bounded pipe draining.
// The supported Linux/macOS CLI fixtures additionally isolate descendants.
func isolateLifecycleHelper(child *exec.Cmd) func() {
	return func() {
		if child.Process != nil {
			_ = child.Process.Kill()
		}
	}
}
