package gitstate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func workspaceFixture(t *testing.T) (*Workspace, WorkspaceInfo, func(...string) string) {
	t.Helper()
	dir, git := seriesFixture(t)
	writeWorkspace(t, filepath.Join(dir, "source.txt"), "baseline\n")
	writeWorkspace(t, filepath.Join(dir, ".gitignore"), "ignored\n")
	git("add", "--", "source.txt", ".gitignore")
	git("commit", "--quiet", "-m", "Source baseline")
	loc := storage.Locations{Home: t.TempDir()}
	w, err := PrepareWorkspace(context.Background(), loc, strings.Repeat("a", 32), dir, value.Hash([]byte("request")))
	if err != nil {
		t.Fatal(err)
	}
	info, err := w.Recover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return w, info, git
}
func writeWorkspace(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func snapWorkspace(t *testing.T, dir string) WorkspaceSnapshot {
	t.Helper()
	s, err := InspectWorkspace(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func gitWorkspace(t *testing.T, dir string, args ...string) string {
	t.Helper()
	b, err := tasks.Git(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestWorkspaceDirtySourcePreservedAndRestartIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, git := seriesFixture(t)
	writeWorkspace(t, filepath.Join(dir, "source.txt"), "baseline\n")
	git("add", "--", "source.txt")
	git("commit", "--quiet", "-m", "Source baseline")
	writeWorkspace(t, filepath.Join(dir, "source.txt"), "foreign staged\n")
	git("add", "--", "source.txt")
	writeWorkspace(t, filepath.Join(dir, "source.txt"), "foreign unstaged\n")
	writeWorkspace(t, filepath.Join(dir, "foreign.txt"), "foreign untracked\n")
	before := snapWorkspace(t, dir)
	loc := storage.Locations{Home: t.TempDir()}
	id := strings.Repeat("b", 32)
	identity := value.Hash([]byte("immutable request"))
	w, err := PrepareWorkspace(ctx, loc, id, dir, identity)
	if err != nil {
		t.Fatal(err)
	}
	info, err := w.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Directory == dir || len(info.SourceChanges) != 2 || info.Branch != "refs/heads/dk-workflows/"+id {
		t.Fatal(info)
	}
	if !value.Equal(before, snapWorkspace(t, dir)) {
		t.Fatal("dirty source was modified")
	}
	if names := gitWorkspace(t, info.Directory, "status", "--porcelain"); names != "" {
		t.Fatal(names)
	}
	writeWorkspace(t, filepath.Join(info.Directory, "owned.txt"), "owned\n")
	after := snapWorkspace(t, info.Directory)
	baseline := *mustWorkspaceRecord(t, w).Expected
	if err = w.AcceptOwned(ctx, baseline, after, []string{"owned.txt"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWorkspace(loc, id, dir, identity)
	if err != nil {
		t.Fatal(err)
	}
	again, err := reopened.Recover(ctx)
	if err != nil || !value.Equal(info.Directory, again.Directory) || len(again.Owned) != 1 {
		t.Fatal(again, err)
	}
	if err = reopened.Check(ctx, "publication"); err != nil {
		t.Fatal(err)
	}
	if !value.Equal(before, snapWorkspace(t, dir)) {
		t.Fatal("restart changed source content/index")
	}
	if _, err = PrepareWorkspace(ctx, loc, id, dir, identity); err == nil {
		t.Fatal("duplicate ownership accepted")
	}
	mismatch, _ := OpenWorkspace(loc, id, dir, value.Hash([]byte("replacement")))
	if _, err = mismatch.Recover(ctx); err == nil {
		t.Fatal("request reassignment accepted")
	}
}
func mustWorkspaceRecord(t *testing.T, w *Workspace) workspaceRecord {
	t.Helper()
	r, err := w.load()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestWorkspaceForeignIndexUnstagedUntrackedRenameModeAndIgnored(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"staged", "unstaged", "untracked", "rename", "mode", "ignored", "symlink", "deleted-directory", "assume-unchanged", "skip-worktree"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, _ := workspaceFixture(t)
			before := snapWorkspace(t, info.Directory)
			switch kind {
			case "assume-unchanged":
				gitWorkspace(t, info.Directory, "update-index", "--assume-unchanged", "--", "source.txt")
			case "skip-worktree":
				gitWorkspace(t, info.Directory, "update-index", "--skip-worktree", "--", "source.txt")
			case "staged":
				writeWorkspace(t, filepath.Join(info.Directory, "source.txt"), "staged")
				gitWorkspace(t, info.Directory, "add", "--", "source.txt")
			case "unstaged":
				writeWorkspace(t, filepath.Join(info.Directory, "source.txt"), "unstaged")
			case "untracked":
				writeWorkspace(t, filepath.Join(info.Directory, "foreign.txt"), "foreign")
			case "rename":
				gitWorkspace(t, info.Directory, "mv", "--", "source.txt", "renamed.txt")
			case "mode":
				if err := os.Chmod(filepath.Join(info.Directory, "source.txt"), 0700); err != nil {
					t.Fatal(err)
				}
			case "ignored":
				writeWorkspace(t, filepath.Join(info.Directory, "ignored"), "foreign ignored")
				if got := gitWorkspace(t, info.Directory, "check-ignore", "--", "ignored"); got != "ignored" {
					t.Fatal("fixture ignore rule inactive", got)
				}
			case "symlink":
				if err := os.Symlink("/foreign/target", filepath.Join(info.Directory, "link")); err != nil {
					t.Fatal(err)
				}
			case "deleted-directory":
				writeWorkspace(t, filepath.Join(info.Directory, "sub", "file"), "nested")
				after := snapWorkspace(t, info.Directory)
				if err := w.AcceptOwned(ctx, before, after, []string{"sub/file"}); err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(filepath.Join(info.Directory, "sub")); err != nil {
					t.Fatal(err)
				}
			}
			observed := snapWorkspace(t, info.Directory)
			if kind == "ignored" {
				if changed := changedWorkspacePaths(before, observed); !value.Equal(changed, []string{"ignored"}) {
					t.Fatal("ignored payload is not the sole transition", changed)
				}
				if file, ok := observed.Files["ignored"]; !ok || file.Hash != value.Hash([]byte("foreign ignored")) {
					t.Fatal("ignored payload was not captured", file)
				}
				if got := gitWorkspace(t, info.Directory, "ls-files", "--others", "--exclude-standard"); got != "" {
					t.Fatal("fixture also has ordinary untracked content", got)
				}
			}
			for _, boundary := range []string{"admission", "acceptance", "validation", "staging", "publication"} {
				if err := w.Check(ctx, boundary); err == nil {
					t.Fatalf("%s accepted %s", boundary, kind)
				}
			}
			if _, err := w.Recover(ctx); err == nil {
				t.Fatal("recovery silently adopted foreign change")
			}
			if !value.Equal(observed, snapWorkspace(t, info.Directory)) {
				t.Fatal("foreign content altered")
			}
		})
	}
}
func TestWorkspaceReceiptRejectsConcurrentPathsAndIndexDrift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	before := snapWorkspace(t, info.Directory)
	writeWorkspace(t, filepath.Join(info.Directory, "owned.txt"), "owned")
	after := snapWorkspace(t, info.Directory)
	writeWorkspace(t, filepath.Join(info.Directory, "foreign.txt"), "concurrent")
	if err := w.AcceptOwned(ctx, before, after, []string{"owned.txt"}); err == nil {
		t.Fatal("stale post-effect accepted")
	}
	current := snapWorkspace(t, info.Directory)
	if err := w.AcceptOwned(ctx, before, current, []string{"owned.txt"}); err == nil {
		t.Fatal("unexpected concurrent path accepted")
	}
	if len(mustWorkspaceRecord(t, w).Owned) != 0 {
		t.Fatal("failed receipt changed ownership")
	}
	if err := os.Remove(filepath.Join(info.Directory, "foreign.txt")); err != nil {
		t.Fatal(err)
	}
	gitWorkspace(t, info.Directory, "add", "--", "owned.txt")
	if err := w.AcceptOwned(ctx, before, after, []string{"owned.txt"}); err == nil {
		t.Fatal("concurrent index stage accepted")
	}
	if err := w.AcceptOwned(ctx, after, snapWorkspace(t, info.Directory), []string{"owned.txt"}); err == nil {
		t.Fatal("foreign preimage accepted")
	}
}
func TestWorkspaceOwnedRenameModeAndUnstagedBytesSurviveRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	before := snapWorkspace(t, info.Directory)
	gitWorkspace(t, info.Directory, "mv", "--", "source.txt", "renamed.txt")
	if err := os.Chmod(filepath.Join(info.Directory, "renamed.txt"), 0700); err != nil {
		t.Fatal(err)
	}
	writeWorkspace(t, filepath.Join(info.Directory, "owned.txt"), "untracked")
	after := snapWorkspace(t, info.Directory)
	if err := w.AcceptOwned(ctx, before, after, []string{"source.txt", "renamed.txt", "owned.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	for _, boundary := range []string{"validation", "staging", "publication"} {
		if err := w.Check(ctx, boundary); err != nil {
			t.Fatal(err)
		}
	}
	r := mustWorkspaceRecord(t, w)
	if len(r.Owned) != 3 || !value.Equal(*r.Expected, after) {
		t.Fatal(r)
	}
}
func TestWorkspaceCreationCrashWindowsAndCollision(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"intent", "branch-effect", "branch-receipt", "worktree-effect", "same-head-collision", "path-collision"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dir, git := seriesFixture(t)
			loc := storage.Locations{Home: t.TempDir()}
			w, err := PrepareWorkspace(ctx, loc, strings.Repeat("c", 32), dir, value.Hash([]byte("request")))
			if err != nil {
				t.Fatal(err)
			}
			r := mustWorkspaceRecord(t, w)
			if phase != "intent" && phase != "path-collision" {
				marker := "dk-workflows workspace " + r.ID
				if phase == "same-head-collision" {
					marker = "foreign branch"
				}
				git("update-ref", "--create-reflog", "-m", marker, r.Branch, r.Base, strings.Repeat("0", len(r.Base)))
			}
			if phase == "branch-receipt" || phase == "worktree-effect" {
				r.State = "branch"
				if err = storage.Write(filepath.Join(w.root, "workspace.json"), r); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "worktree-effect" {
				git("worktree", "add", "--", r.Directory, strings.TrimPrefix(r.Branch, "refs/heads/"))
			}
			if phase == "path-collision" {
				writeWorkspace(t, filepath.Join(r.Directory, "foreign"), "preserve")
			}
			info, err := w.Recover(ctx)
			if phase == "same-head-collision" || phase == "path-collision" {
				if err == nil {
					t.Fatal("adopted collision")
				}
				if phase == "path-collision" {
					b, _ := os.ReadFile(filepath.Join(r.Directory, "foreign"))
					if string(b) != "preserve" {
						t.Fatal("foreign path changed")
					}
				}
				return
			}
			if err != nil {
				t.Fatal(info, err)
			}
			again, err := w.Recover(ctx)
			if err != nil || !value.Equal(info, again) {
				t.Fatal(again, err)
			}
			raw := git("worktree", "list", "--porcelain")
			if strings.Count(raw, "worktree "+r.Directory+"\n") != 1 {
				t.Fatal("duplicate workspace", raw)
			}
		})
	}
}
func TestWorkspaceDeletedWorktreeAndMissingLedgerFailClosed(t *testing.T) {
	t.Parallel()
	for _, owned := range []bool{false, true} {
		t.Run(map[bool]string{false: "clean", true: "owned-effects"}[owned], func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, git := workspaceFixture(t)
			if owned {
				before := snapWorkspace(t, info.Directory)
				writeWorkspace(t, filepath.Join(info.Directory, "owned"), "important")
				if err := w.AcceptOwned(ctx, before, snapWorkspace(t, info.Directory), []string{"owned"}); err != nil {
					t.Fatal(err)
				}
			}
			ledger, _ := os.ReadFile(filepath.Join(w.root, "workspace.json"))
			if err := os.RemoveAll(info.Directory); err != nil {
				t.Fatal(err)
			}
			again, err := w.Recover(ctx)
			if owned {
				if err == nil {
					t.Fatal("deleted owned bytes silently replaced")
				}
				after, _ := os.ReadFile(filepath.Join(w.root, "workspace.json"))
				if string(after) != string(ledger) {
					t.Fatal("owned ledger changed")
				}
			} else if err != nil || again.Branch != info.Branch || again.Directory != info.Directory {
				t.Fatal(again, err)
			}
			if head := git("rev-parse", info.Branch); head != info.Base {
				t.Fatal("history changed")
			}
			if err := os.Remove(filepath.Join(w.root, "workspace.json")); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Recover(ctx); err == nil {
				t.Fatal("missing ownership ledger recreated")
			}
		})
	}
}
func TestWorkspaceExternalCommitPreservesAuthorAndBlocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	writeWorkspace(t, filepath.Join(info.Directory, "external"), "external commit")
	gitWorkspace(t, info.Directory, "add", "--", "external")
	gitWorkspace(t, info.Directory, "-c", "user.name=External Author", "-c", "user.email=external@example.invalid", "commit", "--quiet", "-m", "External history")
	head := gitWorkspace(t, info.Directory, "rev-parse", "HEAD")
	if err := w.Check(ctx, "publication"); err == nil {
		t.Fatal("external commit accepted")
	}
	if _, err := w.Recover(ctx); err == nil {
		t.Fatal("external history reset")
	}
	if got := gitWorkspace(t, info.Directory, "show", "--no-patch", "--format=%H %an <%ae>", "HEAD"); got != head+" External Author <external@example.invalid>" {
		t.Fatal(got)
	}
}

func TestWorkspaceKnownForeignDeletionCannotBecomeCleanRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	writeWorkspace(t, filepath.Join(info.Directory, "foreign"), "unrelated important bytes")
	if err := w.Check(ctx, "validation"); err == nil {
		t.Fatal("foreign bytes accepted")
	}
	r := mustWorkspaceRecord(t, w)
	if !r.ForeignPending || r.Foreign == "" {
		t.Fatal("foreign observation not retained")
	}
	if err := os.RemoveAll(info.Directory); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Recover(ctx); err == nil {
		t.Fatal("known foreign history silently replaced")
	}
	if _, err := os.Stat(info.Directory); !os.IsNotExist(err) {
		t.Fatal("deleted foreign worktree was recreated", err)
	}
	if got := mustWorkspaceRecord(t, w); got.Foreign != r.Foreign || !got.ForeignPending {
		t.Fatal("foreign history discarded")
	}
}
func TestWorkspaceReceiptSamePathRaceAndDamagedHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	before := snapWorkspace(t, info.Directory)
	writeWorkspace(t, filepath.Join(info.Directory, "source.txt"), "authorized bytes")
	after := snapWorkspace(t, info.Directory)
	writeWorkspace(t, filepath.Join(info.Directory, "source.txt"), "concurrent bytes")
	if err := w.AcceptOwned(ctx, before, after, []string{"source.txt"}); err == nil {
		t.Fatal("same-path concurrent bytes adopted")
	}
	writeWorkspace(t, filepath.Join(info.Directory, "source.txt"), "authorized bytes")
	if err := w.AcceptOwned(ctx, before, after, []string{"source.txt"}); err != nil {
		t.Fatal(err)
	}
	r := mustWorkspaceRecord(t, w)
	if r.Receipt == "" {
		t.Fatal("ownership receipt missing")
	}
	if err := os.WriteFile(filepath.Join(w.root, "receipts", r.Receipt+".json"), []byte(`{"schema":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Recover(ctx); err == nil {
		t.Fatal("damaged owned history accepted")
	}
	if err := w.Check(ctx, "publication"); err == nil {
		t.Fatal("damaged owned history authorized publication")
	}
}

func TestWorkspaceCleanRecreationInterruptedBeforeReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, git := workspaceFixture(t)
	r := mustWorkspaceRecord(t, w)
	if err := os.RemoveAll(info.Directory); err != nil {
		t.Fatal(err)
	}
	r.Recreating = true
	if err := storage.Write(filepath.Join(w.root, "workspace.json"), r); err != nil {
		t.Fatal(err)
	}
	git("worktree", "remove", info.Directory)
	git("worktree", "add", "--", info.Directory, strings.TrimPrefix(info.Branch, "refs/heads/"))
	again, err := w.Recover(ctx)
	if err != nil || !value.Equal(info, again) {
		t.Fatal(again, err)
	}
	current := mustWorkspaceRecord(t, w)
	if current.Recreating || current.Initial != r.Initial || !value.Equal(current.Expected, r.Expected) || current.Base != r.Base {
		t.Fatal("recreation changed retained evidence", current)
	}
}
func TestWorkspaceInterruptedCreationDirtSurvivesDeletionAsBlockedHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, git := seriesFixture(t)
	loc := storage.Locations{Home: t.TempDir()}
	w, err := PrepareWorkspace(ctx, loc, strings.Repeat("f", 32), dir, value.Hash([]byte("request")))
	if err != nil {
		t.Fatal(err)
	}
	r := mustWorkspaceRecord(t, w)
	git("update-ref", "--create-reflog", "-m", "dk-workflows workspace "+r.ID, r.Branch, r.Base, strings.Repeat("0", len(r.Base)))
	git("worktree", "add", "--", r.Directory, strings.TrimPrefix(r.Branch, "refs/heads/"))
	writeWorkspace(t, filepath.Join(r.Directory, "foreign"), "foreign before ready")
	if _, err = w.Recover(ctx); err == nil {
		t.Fatal("interrupted creation adopted foreign bytes")
	}
	if err = os.RemoveAll(r.Directory); err != nil {
		t.Fatal(err)
	}
	if _, err = w.Recover(ctx); err == nil {
		t.Fatal("interrupted foreign history erased by recreation")
	}
}
func TestWorkspaceBranchReplacementIsNotOwned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, git := workspaceFixture(t)
	// Keep the branch object reachable while replacing only its ownership marker.
	git("update-ref", "-d", info.Branch)
	git("update-ref", "--create-reflog", "-m", "foreign replacement", info.Branch, info.Base, strings.Repeat("0", len(info.Base)))
	if err := w.Check(ctx, "publication"); err == nil {
		t.Fatal("foreign replacement branch adopted")
	}
	if _, err := w.Recover(ctx); err == nil {
		t.Fatal("foreign replacement branch recovered")
	}
}

func workspaceSemanticFixture(t *testing.T) (*Workspace, WorkspaceInfo) {
	t.Helper()
	ctx := context.Background()
	dir, git := seriesFixture(t)
	writeWorkspace(t, filepath.Join(dir, "empty.txt"), "")
	writeWorkspace(t, filepath.Join(dir, "executable"), "executable bytes\n")
	if err := os.Chmod(filepath.Join(dir, "executable"), 0755); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "empty.txt", "executable")
	git("commit", "--quiet", "-m", "Index and executable baseline")
	loc := storage.Locations{Home: t.TempDir()}
	w, err := PrepareWorkspace(ctx, loc, strings.Repeat("a", 32), dir, value.Hash([]byte("semantic request")))
	if err != nil {
		t.Fatal(err)
	}
	info, err := w.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return w, info
}
func TestWorkspaceIntentToAddChangesEffectiveIndexAndPreservesHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info := workspaceSemanticFixture(t)
	before := snapWorkspace(t, info.Directory)
	writeWorkspace(t, filepath.Join(info.Directory, "owned"), "prior authorized effect")
	if err := w.AcceptOwned(ctx, before, snapWorkspace(t, info.Directory), []string{"owned"}); err != nil {
		t.Fatal(err)
	}
	before = snapWorkspace(t, info.Directory)
	prior := mustWorkspaceRecord(t, w)
	listing := gitWorkspace(t, info.Directory, "ls-files", "--stage", "-v", "-z")
	gitWorkspace(t, info.Directory, "rm", "--cached", "--", "empty.txt")
	gitWorkspace(t, info.Directory, "add", "-N", "--", "empty.txt")
	after := snapWorkspace(t, info.Directory)
	if got := gitWorkspace(t, info.Directory, "ls-files", "--stage", "-v", "-z"); got != listing {
		t.Fatal("fixture did not preserve the previously captured index listing")
	}
	if !value.Equal(before.Files, after.Files) {
		t.Fatal("fixture changed ordinary file/index evidence")
	}
	if value.Equal(before.Staged, after.Staged) || value.Equal(before, after) {
		t.Fatal("intent-to-add semantics were not captured")
	}
	if got := gitWorkspace(t, info.Directory, "diff", "--cached", "--name-status"); got != "D\tempty.txt" {
		t.Fatal("fixture did not change staged semantics", got)
	}
	if paths := changedWorkspacePaths(before, after); !value.Equal(paths, []string{"empty.txt"}) {
		t.Fatal("semantic index delta not attributed to exact path", paths)
	}
	for _, boundary := range []string{"admission", "acceptance", "validation", "staging", "publication", "editing"} {
		if err := w.Check(ctx, boundary); err == nil {
			t.Fatal("intent-to-add accepted at", boundary)
		}
	}
	if _, err := w.Recover(ctx); err == nil {
		t.Fatal("foreign effective index adopted on recovery")
	}
	if !value.Equal(after, snapWorkspace(t, info.Directory)) {
		t.Fatal("gates changed foreign staged semantics")
	}
	current := mustWorkspaceRecord(t, w)
	if current.Receipt != prior.Receipt || !value.Equal(current.Expected, prior.Expected) || !value.Equal(current.Owned, prior.Owned) {
		t.Fatal("foreign index change rewrote ownership history")
	}
	// Restore the exact expected index without resetting the retained receipt chain.
	gitWorkspace(t, info.Directory, "add", "--", "empty.txt")
	if _, err := w.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.Check(ctx, "publication"); err != nil {
		t.Fatal(err)
	}
	if current = mustWorkspaceRecord(t, w); current.Receipt != prior.Receipt || !value.Equal(current.Owned, prior.Owned) {
		t.Fatal("index restoration reset ownership")
	}
}
func TestWorkspaceOwnerExecuteBitChangeIsForeign(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info := workspaceSemanticFixture(t)
	before := snapWorkspace(t, info.Directory)
	path := filepath.Join(info.Directory, "executable")
	if err := os.Chmod(path, 0655); err != nil {
		t.Fatal(err)
	}
	after := snapWorkspace(t, info.Directory)
	if !before.Files["executable"].Executable || after.Files["executable"].Executable {
		t.Fatal("owner execute evidence did not change")
	}
	if a, b := before.Files["executable"], after.Files["executable"]; a.Hash != b.Hash || !value.Equal(a.Index, b.Index) {
		t.Fatal("fixture also changed bytes/index")
	}
	if stat, err := os.Stat(path); err != nil || stat.Mode()&0111 == 0 {
		t.Fatal("fixture did not retain other execute bits", stat, err)
	}
	for _, boundary := range []string{"admission", "acceptance", "validation", "staging", "publication", "editing"} {
		if err := w.Check(ctx, boundary); err == nil {
			t.Fatal("owner execute change accepted at", boundary)
		}
	}
	if _, err := w.Recover(ctx); err == nil {
		t.Fatal("owner execute change adopted")
	}
	if !value.Equal(after, snapWorkspace(t, info.Directory)) {
		t.Fatal("foreign executable mode changed by gates")
	}
}
func TestWorkspaceNewIndexEvidenceMissingOrUnsupportedFailsClosed(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"old-schema", "missing-staged", "null-staged", "invalid-staged"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info := workspaceSemanticFixture(t)
			before := snapWorkspace(t, info.Directory)
			writeWorkspace(t, filepath.Join(info.Directory, "owned"), "prior authorized effect")
			if err := w.AcceptOwned(ctx, before, snapWorkspace(t, info.Directory), []string{"owned"}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(w.root, "workspace.json")
			record, err := storage.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			expected := value.Obj(record["expected"])
			switch damage {
			case "old-schema":
				record["schema"] = 1
			case "missing-staged":
				delete(expected, "staged")
			case "null-staged":
				expected["staged"] = nil
			case "invalid-staged":
				expected["staged"] = value.Map{"empty.txt": "unsupported index semantics"}
			}
			if err = storage.Write(path, record); err != nil {
				t.Fatal(err)
			}
			damaged, _ := os.ReadFile(path)
			if _, err = w.Recover(ctx); err == nil {
				t.Fatal("damaged index evidence recovered")
			}
			if err = w.Check(ctx, "publication"); err == nil {
				t.Fatal("damaged index evidence authorized publication")
			}
			if current, _ := os.ReadFile(path); string(current) != string(damaged) {
				t.Fatal("damaged ownership history was replaced")
			}
			if current := snapWorkspace(t, info.Directory); !value.Equal(current.Files["owned"].Hash, value.Hash([]byte("prior authorized effect"))) {
				t.Fatal("owned content changed")
			}
		})
	}
}

func TestSourceChangesRejectsInvalidRenameOrigin(t *testing.T) {
	t.Parallel()
	dir, git := seriesFixture(t)
	const path = "old-\xff"
	writeWorkspace(t, filepath.Join(dir, path), "rename\n")
	git("add", "--", path)
	git("commit", "--quiet", "-m", "Add source")
	git("mv", "--", path, "new")
	if _, err := sourceChanges(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "invalid Git rename source") {
		t.Fatal(err)
	}
}

func TestWorkspaceDirectoryReplacedByFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, git := seriesFixture(t)
	paths := []string{"parent/direct", "parent/nested/deep"}
	for _, path := range paths {
		writeWorkspace(t, filepath.Join(dir, path), "original\n")
	}
	git("add", ".")
	git("commit", "--quiet", "-m", "Add tracked descendants")
	parent := filepath.Join(dir, "parent")
	if err := os.Rename(parent, filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	writeWorkspace(t, parent, "replacement\n")
	snapshot, err := InspectWorkspace(ctx, dir)
	if err != nil || snapshot.Files["parent"].Kind != "file" {
		t.Fatal("replacement file missing", err)
	}
	for _, path := range paths {
		if state := snapshot.Files[path]; state.Kind != "missing" || len(state.Index) != 1 {
			t.Fatal(path, state)
		}
	}
	if err := os.Rename(parent, filepath.Join(dir, "other")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", parent); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectWorkspace(ctx, dir); err == nil {
		t.Fatal("symlink parent was treated as a missing directory")
	}
}
