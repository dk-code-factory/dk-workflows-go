package knowledgecache

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDerivedCacheRecovery(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	selected := selectedKnowledge("retained proof")
	digest := value.MustDigest(selected)
	var previous string
	for _, dir := range []string{"original", "original", "empty"} {
		h := cacheOpen(t, filepath.Join(root, dir), "github.com/o/r", selected)
		if dir == "original" && previous != "" && string(h.Snapshot().ID) != previous {
			t.Fatal("closed snapshot was not reused")
		}
		previous = string(h.Snapshot().ID)
		if cachedSummary(t, h) != "retained proof" || value.MustDigest(selected) != digest {
			t.Fatal("lost original evidence")
		}
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func BenchmarkDerivedCache(b *testing.B) {
	if runtime.GOOS != "linux" {
		b.Skip("Linux file store required")
	}
	for _, mode := range []string{"rebuild", "reopen"} {
		b.Run(mode, func(b *testing.B) {
			selected := selectedKnowledge(strings.Repeat("example ", 128))
			open := func(root string) string {
				h, err := Open(b.Context(), root, "github.com/o/r", selected)
				if err != nil {
					b.Fatal(err)
				}
				id := string(h.Snapshot().ID)
				if err = h.Close(); err != nil {
					b.Fatal(err)
				}
				return id
			}
			root := filepath.Join(b.TempDir(), "cache")
			id := open(root)
			for b.Loop() {
				if mode == "rebuild" {
					b.StopTimer()
					root = filepath.Join(b.TempDir(), "cache")
					b.StartTimer()
				}
				if got := open(root); got == "" || mode == "reopen" && got != id {
					b.Fatal("unexpected snapshot", got)
				}
			}
		})
	}
}
