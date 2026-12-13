package decisions

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Read-only API validation spends no provider quota and never saves to the
// user's workflow catalog. Full native discovery is a separate opt-in exercise.
func TestLiveScyllaDecisionEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("DK_WORKFLOWS_LIVE_SCYLLA_EVIDENCE") != "1" {
		t.Skip("explicit live GitHub evidence opt-in required")
	}
	s, _ := fixture(t)
	s.Repository = "github.com/scylladb/scylla-rust-driver"
	e := Evidence{Store: s, Directory: t.TempDir(), API: github.CLI{Host: "github.com"}}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	for _, n := range []int{937, 578, 1647, 1788, 2110, 2160} {
		result, err := e.Pull(ctx, n)
		if err != nil {
			t.Fatal(n, err)
		}
		src := value.String(result["source"])
		offset := 0
		pages := 0
		for {
			page, err := e.Proof(src, offset)
			if err != nil {
				t.Fatal(n, err)
			}
			b, _ := json.Marshal(page)
			if len(b) > PageBytes {
				t.Fatal("live discussion bypassed page admission", n, len(b))
			}
			pages++
			next, ok := page["next_offset"]
			if !ok {
				break
			}
			offset = value.Int(next)
		}
		t.Logf("PR #%d: captured complete paginated conversation as individual source proofs; index pages=%d", n, pages)
	}
}
