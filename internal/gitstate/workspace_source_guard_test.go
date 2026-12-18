package gitstate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestWorkspaceGuardWaitsForOwnedSourceReceipt(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"admission", "acceptance"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, _ := workspaceFixture(t)
			before, err := w.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			release, err := LockSourceEdits(ctx, filepath.Dir(filepath.Dir(w.root)), info.Directory, []string{"owned.go"})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if release != nil {
					release()
				}
			}()
			writeWorkspace(t, filepath.Join(info.Directory, "owned.go"), "package owned\n")
			after := snapWorkspace(t, info.Directory)
			// The effect has written its admitted bytes but still owns the source
			// locks until its exact ownership receipt is durable. A sibling guard
			// must wait, without recording those transient bytes as foreign.
			wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			err = w.CheckBetweenEffects(wait, boundary)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("guard observed an effect before its receipt", err)
			}
			r := mustWorkspaceRecord(t, w)
			if r.ForeignPending || r.Foreign != "" || !value.Equal(*r.Expected, before) {
				t.Fatal("waiting guard changed ownership", r)
			}
			if err = w.AcceptOwned(ctx, before, after, []string{"owned.go"}); err != nil {
				t.Fatal(err)
			}
			release()
			release = nil
			if err = w.CheckBetweenEffects(ctx, boundary); err != nil {
				t.Fatal("guard rejected completed sibling effect", err)
			}
			writeWorkspace(t, filepath.Join(info.Directory, "foreign.go"), "package foreign\n")
			if err = w.CheckBetweenEffects(ctx, boundary); err == nil || !strings.Contains(err.Error(), "foreign") {
				t.Fatal("guard accepted unowned source bytes", err)
			}
			raw, err := os.ReadFile(filepath.Join(info.Directory, "foreign.go"))
			if err != nil || string(raw) != "package foreign\n" {
				t.Fatal("guard changed foreign content", string(raw), err)
			}
		})
	}
}
