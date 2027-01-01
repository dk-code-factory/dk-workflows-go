package main

import (
	"io"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
)

func TestRetryCommandAuthority(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	for _, action := range []string{"publish", "reconcile"} {
		args := []string{action, "--pr", "https://github.com/o/r/pull/1", "--head", strings.Repeat("a", 40), "--operation", "private.json"}
		if action == "reconcile" {
			args = append(args, "--authorize-retry")
		}
		err := retryCommand(t.Context(), args, io.Discard, io.Discard, loc)
		if err == nil || !strings.Contains(err.Error(), "authorize-retry") {
			t.Fatal(action, err)
		}
	}
}
