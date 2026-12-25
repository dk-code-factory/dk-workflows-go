package gitstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func preparedCommitFixture(t *testing.T) (*Workspace, WorkspaceInfo, CommitPlan) {
	t.Helper()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	writeWorkspace(t, filepath.Join(info.Directory, "owned"), "accepted\n")
	after, e := inspectWorkspaceWithModes(ctx, info.Directory, &before)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.AcceptOwned(ctx, before, after, []string{"owned"}); e != nil {
		t.Fatal(e)
	}
	p, e := w.PlanCommits(ctx, commitScope(info.Base), []CommitGroup{{Paths: []string{"owned"}, Message: "Accept owned\n"}}, commitAllow)
	if e != nil {
		t.Fatal(e)
	}
	return w, info, p
}

// The child is killed while holding the real native index inode. SIGKILL skips
// deferred cleanup, unlike returned-error fault hooks. os.Exit(1) also skips defers.
func TestCommitProcessDeathLockRecovery(t *testing.T) {
	t.Parallel()
	type childInput struct{ Root, Source, Identity, ID, Plan, Phase, Ready string }
	if raw := os.Getenv("DK_COMMIT_DEATH_CHILD"); raw != "" {
		var in childInput
		if e := json.Unmarshal([]byte(raw), &in); e != nil {
			t.Fatal(e)
		}
		w := &Workspace{root: in.Root, source: in.Source, identity: in.Identity, id: in.ID}
		_, e := w.ApplyCommits(context.Background(), in.Plan, commitAllow, func(phase string) error {
			if phase == in.Phase {
				if e := os.WriteFile(in.Ready, []byte(phase), 0600); e != nil {
					return e
				}
				for {
					time.Sleep(time.Second)
				}
			}
			return nil
		})
		t.Fatal("child did not stop at fault", e)
		return
	}
	for _, phase := range []string{"before-index-lock", "after-lock", "before-ref", "after-ref", "after-index", "after-receipt"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, p := preparedCommitFixture(t)
			ready := filepath.Join(t.TempDir(), "ready")
			raw, _ := json.Marshal(childInput{w.root, w.source, w.identity, w.id, p.ID, phase, ready})
			cmd := exec.Command(os.Args[0], "-test.run=^TestCommitProcessDeathLockRecovery$")
			cmd.Env = append(os.Environ(), "DK_COMMIT_DEATH_CHILD="+string(raw))
			var logs bytes.Buffer
			cmd.Stdout = &logs
			cmd.Stderr = &logs
			if e := cmd.Start(); e != nil {
				t.Fatal(e)
			}
			joined := false
			defer func() {
				if !joined {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, e := os.Stat(ready); e == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("child did not reach death window")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if e := cmd.Process.Kill(); e != nil {
				t.Fatal(e)
			}
			waitErr := cmd.Wait()
			var exit *exec.ExitError
			if !errors.As(waitErr, &exit) {
				t.Fatal("child did not report process death", waitErr)
			}
			status, ok := exit.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
				t.Fatal("child did not die from actual SIGKILL", waitErr)
			}
			t.Logf("killed native child pid=%d phase=%s signal=%s", cmd.Process.Pid, phase, status.Signal())
			joined = true
			record, e := w.load()
			if e != nil {
				t.Fatal(e)
			}
			index := filepath.Join(record.GitDirectory, "index")
			_, state, e := w.ReconcileCommits(ctx)
			if phase == "after-ref" {
				if e == nil || state != "uncertain" {
					t.Fatal(state, e)
				}
				if _, e = os.Stat(index + ".lock"); e != nil {
					t.Fatal("mixed effect discarded lock evidence", e)
				}
				if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e == nil {
					t.Fatal("mixed effect replayed")
				}
				return
			}
			expected := "not-applied"
			if phase == "after-index" || phase == "after-receipt" {
				expected = "applied"
			}
			if e != nil || state != expected {
				t.Fatal(state, e, logs.String())
			}
			for _, path := range []string{index + ".lock", commitIndexOwner(index, p.ID)} {
				if _, e = os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
					t.Fatal("dead owned lock retained", path, e)
				}
			}
			if _, e = w.Recover(ctx); e != nil {
				t.Fatal(e)
			}
			if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
				t.Fatal("proven original intent did not resume", e)
			}
			if got := gitWorkspace(t, info.Directory, "rev-list", "--count", info.Base+"..HEAD"); got != "1" {
				t.Fatal("duplicate commit", got)
			}
			retained, state, e := w.ReconcileCommits(ctx)
			if e != nil || state != "applied" || retained.ID != p.ID || retained.After.Head != p.After.Head {
				t.Fatal("original identity changed", retained, state, e)
			}
		})
	}
}

func TestCommitLockRecoveryPreservesLiveForeignAndChangedEvidence(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"live", "foreign", "replacement", "content", "changed-preimage"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, _, p := preparedCommitFixture(t)
			r, e := w.load()
			if e != nil {
				t.Fatal(e)
			}
			index := filepath.Join(r.GitDirectory, "index")
			post, _, e := readCommitIndex(w.commitIndexPath(p.IndexAfter))
			if e != nil {
				t.Fatal(e)
			}
			var lock *os.File
			if kind == "foreign" {
				if e = os.WriteFile(index+".lock", []byte("foreign writer"), 0640); e != nil {
					t.Fatal(e)
				}
			} else {
				lock, e = w.createCommitIndexLock(index, p, post, nil)
				if e != nil {
					t.Fatal(e)
				}
				defer lock.Close()
				if kind != "live" {
					if e = lock.Close(); e != nil {
						t.Fatal(e)
					}
				}
				if kind == "replacement" {
					if e = os.Remove(index + ".lock"); e != nil {
						t.Fatal(e)
					}
					if e = os.WriteFile(index+".lock", []byte("foreign replacement"), 0640); e != nil {
						t.Fatal(e)
					}
				}
				if kind == "content" {
					if e = os.WriteFile(index+".lock", []byte("changed owned inode"), 0600); e != nil {
						t.Fatal(e)
					}
				}
				if kind == "changed-preimage" {
					writeWorkspace(t, filepath.Join(r.Directory, "owned"), "foreign edit\n")
				}
			}
			original, e := os.Lstat(index + ".lock")
			if e != nil {
				t.Fatal(e)
			}
			raw, e := os.ReadFile(index + ".lock")
			if e != nil {
				t.Fatal(e)
			}
			_, state, e := w.ReconcileCommits(ctx)
			if kind != "foreign" && (e == nil || state != "uncertain") {
				t.Fatal("unproven lock retired", state, e)
			}
			current, e := os.Lstat(index + ".lock")
			if e != nil || !os.SameFile(original, current) || original.Mode() != current.Mode() {
				t.Fatal("lock identity/mode changed", e)
			}
			after, e := os.ReadFile(index + ".lock")
			if e != nil || !bytes.Equal(raw, after) {
				t.Fatal("lock content changed", e)
			}
			if kind == "foreign" {
				if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e == nil {
					t.Fatal("foreign lock bypassed")
				}
				if _, e = os.Lstat(commitIndexOwner(index, p.ID)); !errors.Is(e, os.ErrNotExist) {
					t.Fatal("failed acquisition left an owner link", e)
				}
				if current, e = os.Lstat(index + ".lock"); e != nil || !os.SameFile(original, current) {
					t.Fatal("foreign lock changed on acquisition", e)
				}
			}
		})
	}
}

func TestCommitRewriteDividerTrailersPreserveExactRawBytes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	original := integrationExternal(t, w, info.Base, "one", "one\n")
	series, e := Series(ctx, w.source, info.Base, original)
	if e != nil {
		t.Fatal(e)
	}
	author := value.Obj(value.Obj(value.List(series["commits"])[0])["author"])
	tree, e := Resolve(ctx, w.source, original, "tree")
	if e != nil {
		t.Fatal(e)
	}
	message := "Original\n\nReviewed-by:  Reviewer <r@example.invalid>\n    folded detail\n\n# ignored comment\n\n---\nExplanation\n"
	original, e = tasks.ControllerCommitTree(ctx, w.source, tree, info.Base, message, author)
	if e != nil {
		t.Fatal(e)
	}
	before, e := Series(ctx, w.source, info.Base, original)
	if e != nil {
		t.Fatal(e)
	}
	for _, spacing := range []string{"  ", " "} {
		candidate, e := tasks.ControllerCommitTree(ctx, w.source, tree, info.Base, "Reword\n\nReviewed-by:"+spacing+"Reviewer <r@example.invalid>\n    folded detail\n\n# ignored comment\n\n---\nExplanation\n", author)
		if e != nil {
			t.Fatal(e)
		}
		after, e := Series(ctx, w.source, info.Base, candidate)
		if e != nil {
			t.Fatal(e)
		}
		e = VerifyRewrite(before, after)
		if spacing == "  " && e != nil {
			t.Fatal("unchanged raw divider trailer rejected", e)
		}
		if spacing == " " && e == nil {
			t.Fatal("normalized trailer interpretation lost raw spacing")
		}
	}
	for _, shape := range []struct{ divider, commentChar, comment string }{{"---", "#", "# ignored"}, {"---\r", "#", "# ignored"}, {"---\tpatch", ";", "; ignored"}} {
		gitWorkspace(t, w.source, "config", "core.commentChar", shape.commentChar)
		text := "Subject\n\nReviewed-by:  Reviewer <r@example.invalid>\n    folded detail\n\n" + shape.comment + "\n\n" + shape.divider + "\nExplanation\n"
		interpreted, err := tasks.ControllerGit(ctx, w.source, "", []byte(text), "interpret-trailers", "--only-trailers", "--only-input")
		if err != nil || len(interpreted) == 0 {
			t.Fatal("native trailer fixture not recognized", shape, err)
		}
		captured, err := rawSeriesTrailerBlock(ctx, w.source, text)
		if err != nil || captured != "Reviewed-by:  Reviewer <r@example.invalid>\n    folded detail" {
			t.Fatal("raw trailer mapping lost comment/divider/folded bytes", shape, captured, err)
		}
	}
	gitWorkspace(t, w.source, "config", "--unset", "core.commentChar")
	ip, e := w.PlanIntegration(ctx, integrationSource(original, info.Base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, ip.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	groups := []RewriteGroup{{Sources: []string{original}, Changes: []RewriteChange{{Path: "one", Content: "one\n", Mode: 0644}}, Message: strings.Replace(message, "Reviewed-by:  ", "Reviewed-by: ", 1)}}
	if _, e = w.PlanRewrite(ctx, commitScope(info.Base), groups, value.Hash([]byte("rewrite permit")), commitAllow); e == nil {
		t.Fatal("actual rewrite altered raw divider trailer")
	}
	if got := gitWorkspace(t, info.Directory, "rev-parse", "HEAD"); got != original {
		t.Fatal("denied rewrite moved branch", got)
	}
}

func TestCommitRewriteEncodedEnvelopeBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	content := strings.Repeat("\x00", 6<<20)
	writeWorkspace(t, filepath.Join(info.Directory, "binary"), content)
	after, e := inspectWorkspaceWithModes(ctx, info.Directory, &before)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.AcceptOwned(ctx, before, after, []string{"binary"}); e != nil {
		t.Fatal(e)
	}
	groups := []RewriteGroup{{Sources: []string{"accepted-owned"}, Changes: []RewriteChange{{Path: "binary", Content: content, Mode: 0644}}, Message: "Retain binary\n"}}
	if _, e = w.PlanRewrite(ctx, commitScope(info.Base), groups, value.Hash([]byte("bounded rewrite permit")), commitAllow); e == nil || !strings.Contains(e.Error(), "encoded") {
		t.Fatal("unreadable encoded envelope admitted", e)
	}
	r, e := w.load()
	if e != nil || r.Commit != "" {
		t.Fatal("rejected proposal published workspace pointer", r.Commit, e)
	}
	if _, e = w.Recover(ctx); e != nil {
		t.Fatal("encoded rejection broke recovery", e)
	}
	// A smaller escaped payload must still survive the real writer/reader/effect.
	content = strings.Repeat("\x00", 1<<20)
	before, e = w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	writeWorkspace(t, filepath.Join(info.Directory, "binary"), content)
	after, e = inspectWorkspaceWithModes(ctx, info.Directory, &before)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.AcceptOwned(ctx, before, after, []string{"binary"}); e != nil {
		t.Fatal(e)
	}
	groups[0].Changes[0].Content = content
	p, e := w.PlanRewrite(ctx, commitScope(info.Base), groups, value.Hash([]byte("bounded rewrite permit")), commitAllow)
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = w.RetainedCommits(p.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
		t.Fatal(e)
	}
	if _, e = w.Recover(ctx); e != nil {
		t.Fatal(e)
	}
	blob, e := tasks.Git(ctx, info.Directory, "show", "HEAD:binary")
	if e != nil || string(blob) != content {
		t.Fatal("accepted escaped payload changed", len(blob), e)
	}
}

func TestCommitActiveLockTakeoverPreservesForeignNativeLock(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"replacement-before-ref", "replacement-after-ref", "content", "mode", "content-after-ref", "mode-after-ref"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, p := preparedCommitFixture(t)
			r, e := w.load()
			if e != nil {
				t.Fatal(e)
			}
			index := filepath.Join(r.GitDirectory, "index")
			var foreign os.FileInfo
			var bytesBefore []byte
			_, e = w.ApplyCommits(ctx, p.ID, commitAllow, func(phase string) error {
				target := "after-lock"
				if strings.HasSuffix(kind, "after-ref") {
					target = "after-ref"
				}
				if phase != target {
					return nil
				}
				if strings.HasPrefix(kind, "replacement") {
					if err := os.Remove(index + ".lock"); err != nil {
						return err
					}
				}
				if strings.HasPrefix(kind, "mode") {
					if err := os.Chmod(index+".lock", 0640); err != nil {
						return err
					}
				} else {
					if err := os.WriteFile(index+".lock", []byte("foreign active lock"), 0640); err != nil {
						return err
					}
				}
				var err error
				foreign, err = os.Lstat(index + ".lock")
				if err != nil {
					return err
				}
				bytesBefore, err = os.ReadFile(index + ".lock")
				return err
			})
			if e == nil || foreign == nil {
				t.Fatal("active lock takeover was not rejected", e)
			}
			current, e := os.Lstat(index + ".lock")
			if e != nil || !os.SameFile(foreign, current) || foreign.Mode() != current.Mode() {
				t.Fatal("foreign active lock replaced/deleted", e)
			}
			raw, e := os.ReadFile(index + ".lock")
			if e != nil || !bytes.Equal(raw, bytesBefore) {
				t.Fatal("foreign active bytes changed", e)
			}
			actual, _, e := readCommitIndex(index)
			if e != nil || value.Hash(actual) != p.IndexBefore {
				t.Fatal("unproven native lock promoted", e)
			}
			expected := p.Before.Head
			if strings.HasSuffix(kind, "after-ref") {
				expected = p.After.Head
			}
			if head := gitWorkspace(t, info.Directory, "rev-parse", "HEAD"); head != expected {
				t.Fatal("lock mismatch passed ref boundary", head, expected)
			}
			if _, state, err := w.ReconcileCommits(ctx); err == nil || state != "uncertain" {
				t.Fatal("takeover evidence was retired or replayed", state, err)
			}
			if kind == "replacement-before-ref" {
				if e = os.Remove(index + ".lock"); e != nil {
					t.Fatal(e)
				}
				if _, state, err := w.ReconcileCommits(ctx); err != nil || state != "not-applied" {
					t.Fatal("foreign completion did not permit proven original recovery", state, err)
				}
				if resumed, err := w.ApplyCommits(ctx, p.ID, commitAllow, nil); err != nil || resumed.ID != p.ID || resumed.After.Head != p.After.Head {
					t.Fatal("original intent changed after foreign completion", resumed.ID, err)
				}
			}

		})
	}
}

func TestCommitReconciliationKeepsReceiptValidUntilLockRetirement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, p := preparedCommitFixture(t)
	stop := errors.New("interrupt after index installation")
	_, err := w.ApplyCommits(ctx, p.ID, commitAllow, func(phase string) error {
		if phase == "after-index" {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	path := filepath.Join(info.Directory, "owned")
	writeWorkspace(t, path, "unexpected\n")
	if _, state, err := w.ReconcileCommits(ctx); err == nil || state != "uncertain" {
		t.Fatal(state, err)
	}
	writeWorkspace(t, path, "accepted\n")
	index := filepath.Join(mustWorkspaceRecord(t, w).GitDirectory, "index")
	owner := commitIndexOwner(index, p.ID)
	if err := os.Link(index, owner); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index+".lock", []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, state, err := w.ReconcileCommits(ctx); err == nil || state != "uncertain" {
		t.Fatal("foreign lock failed to block retirement", state, err)
	}
	receipt := mustWorkspaceRecord(t, w).Receipt
	if receipt == p.ReceiptBefore {
		t.Fatal("missing accepted commit receipt")
	}
	if err := os.Remove(index + ".lock"); err != nil {
		t.Fatal(err)
	}
	if _, state, err := w.ReconcileCommits(ctx); err != nil || state != "applied" || mustWorkspaceRecord(t, w).Receipt != receipt {
		t.Fatal(state, err)
	}
}

func TestCommitLockAcquisitionPreservesChangedOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, _, p := preparedCommitFixture(t)
	index := filepath.Join(mustWorkspaceRecord(t, w).GitDirectory, "index")
	owner := commitIndexOwner(index, p.ID)
	stop := errors.New("stop before linking native lock")
	_, err := w.ApplyCommits(ctx, p.ID, commitAllow, func(phase string) error {
		if phase != "before-index-lock" {
			return nil
		}
		if err := os.WriteFile(owner, []byte("changed owner"), 0600); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(owner); err != nil || string(raw) != "changed owner" {
		t.Fatal("cleanup discarded changed ownership evidence", err)
	}
}
