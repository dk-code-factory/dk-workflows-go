package gitstate

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCommitRetireSupersededIntentRequiresExactOriginals(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"no-retry", "working", "index", "foreign-lock", "lost-index-proof", "unknown-record", "applied", "success"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			w, info, p := preparedCommitFixture(t)
			ctx := tasks.WithContinuation(context.Background(), tasks.Continuation{Retry: true})
			r, e := w.load()
			if e != nil {
				t.Fatal(e)
			}
			switch fault {
			case "no-retry":
				ctx = context.Background()
			case "working":
				writeWorkspace(t, filepath.Join(info.Directory, "owned"), "foreign working\n")
			case "index":
				gitWorkspace(t, info.Directory, "add", "owned")
			case "foreign-lock":
				writeWorkspace(t, filepath.Join(r.GitDirectory, "index.lock"), "foreign lock\n")
			case "lost-index-proof":
				if e = os.Remove(w.commitIndexPath(p.IndexAfter)); e != nil {
					t.Fatal(e)
				}
			case "unknown-record":
				raw, e := os.ReadFile(w.commitPath(p.ID))
				if e != nil {
					t.Fatal(e)
				}
				raw = []byte(strings.Replace(string(raw), `"version":1`, `"version":99`, 1))
				if e = os.WriteFile(w.commitPath(p.ID), raw, 0600); e != nil {
					t.Fatal(e)
				}
			case "applied":
				if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
					t.Fatal(e)
				}
			}
			originalWorkspace, e := os.ReadFile(filepath.Join(w.root, "workspace.json"))
			if e != nil {
				t.Fatal(e)
			}
			originalPlan, e := os.ReadFile(w.commitPath(p.ID))
			if e != nil {
				t.Fatal(e)
			}
			before, e := inspectWorkspaceWithModes(ctx, info.Directory, &p.Before)
			if e != nil {
				t.Fatal(e)
			}
			index, mode, e := readCommitIndex(filepath.Join(r.GitDirectory, "index"))
			if e != nil {
				t.Fatal(e)
			}
			refs := gitWorkspace(t, info.Directory, "show-ref")
			err := w.RetirePreparedCommits(ctx, p.ID)
			after, e := inspectWorkspaceWithModes(ctx, info.Directory, &p.Before)
			if e != nil || !value.Equal(before, after) {
				t.Fatal("retirement changed physical source/history", e)
			}
			next, nextMode, e := readCommitIndex(filepath.Join(r.GitDirectory, "index"))
			if e != nil || !bytes.Equal(index, next) || mode != nextMode || gitWorkspace(t, info.Directory, "show-ref") != refs {
				t.Fatal("retirement changed original index/refs", e)
			}
			if fault == "success" {
				if err != nil {
					t.Fatal(err)
				}
				row, e := w.load()
				if e != nil || row.Commit != "" || len(row.RetiredCommits) != 1 || row.RetiredCommits[0] != p.ID {
					t.Fatal("original preparation not archived", row, e)
				}
				retained, e := w.loadCommit(p.ID)
				if e != nil || retained.State != "not-applied" || !value.Equal(retained.Plan, p) {
					t.Fatal("original plan changed", retained, e)
				}
				if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e == nil {
					t.Fatal("retired candidate replayed")
				}
			} else {
				if err == nil {
					t.Fatal("changed/unapproved preparation retired")
				}
				raw, e := os.ReadFile(filepath.Join(w.root, "workspace.json"))
				if e != nil || !bytes.Equal(raw, originalWorkspace) {
					t.Fatal("rejection changed workspace", e)
				}
				raw, e = os.ReadFile(w.commitPath(p.ID))
				if e != nil || !bytes.Equal(raw, originalPlan) {
					t.Fatal("rejection changed original plan", e)
				}
				if fault == "foreign-lock" {
					raw, e = os.ReadFile(filepath.Join(r.GitDirectory, "index.lock"))
					if e != nil || string(raw) != "foreign lock\n" {
						t.Fatal("foreign lock changed", e)
					}
				}
			}
		})
	}
}

func TestCommitSourceContinuationRewindsOnlyProvenAppliedCommit(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"unchanged", "foreign-index", "lost-index-proof", "receipt-paths", "record-version", "receipt-after"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, p := preparedCommitFixture(t)
			if _, e := w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
				t.Fatal(e)
			}
			r, e := w.load()
			if e != nil {
				t.Fatal(e)
			}
			receipt, e := w.readEvidence("receipts", r.Receipt)
			if e != nil {
				t.Fatal(e)
			}
			index := sourceSnapshotIndex(p.After)
			switch fault {
			case "foreign-index":
				index["head"] = p.Before.Head
			case "lost-index-proof":
				if e = os.Remove(w.commitIndexPath(p.IndexBefore)); e != nil {
					t.Fatal(e)
				}
			case "receipt-paths":
				receipt["paths"] = []any{"foreign"}
			case "record-version":
				raw, e := os.ReadFile(w.commitPath(p.ID))
				if e != nil {
					t.Fatal(e)
				}
				raw = []byte(strings.Replace(string(raw), `"version":1`, `"version":99`, 1))
				if e = os.WriteFile(w.commitPath(p.ID), raw, 0600); e != nil {
					t.Fatal(e)
				}
			case "receipt-after":
				receipt["after"] = value.MustDigest(p.Before)
			}
			before := snapWorkspace(t, info.Directory)
			got, err := w.rewindSourceCommit(ctx, receipt, index)
			if fault == "unchanged" {
				if err != nil || !value.Equal(got, sourceSnapshotIndex(p.Before)) {
					t.Fatal(got, err)
				}
			} else if err == nil {
				t.Fatal("unknown continuation proof admitted", fault)
			}
			if !value.Equal(before, snapWorkspace(t, info.Directory)) {
				t.Fatal("continuation proof changed source/index/history")
			}
		})
	}
}
