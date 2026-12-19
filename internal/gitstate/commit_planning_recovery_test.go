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

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func acceptedRewritePlanningFixture(t *testing.T) (*Workspace, WorkspaceInfo) {
	t.Helper()
	w, info, _ := workspaceFixture(t)
	before, e := w.Snapshot(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	writeWorkspace(t, filepath.Join(info.Directory, "owned"), "one\ntwo\n")
	after, e := inspectWorkspaceWithModes(context.Background(), info.Directory, &before)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.AcceptOwned(context.Background(), before, after, []string{"owned"}); e != nil {
		t.Fatal(e)
	}
	return w, info
}
func planningRewriteGroups() []RewriteGroup {
	return []RewriteGroup{
		{Sources: []string{"accepted-owned"}, Changes: []RewriteChange{{Path: "owned", Content: "one\n", Mode: 0644}}, Message: "First accepted line\n"},
		{Sources: []string{"accepted-owned"}, Changes: []RewriteChange{{Path: "owned", Content: "one\ntwo\n", Mode: 0644}}, Message: "Second accepted line\n"},
	}
}

// Stop inside PlanRewrite itself: neither test removes pins from a completed plan.
func TestCommitRewritePlanningProcessDeathRecovery(t *testing.T) {
	t.Parallel()
	type input struct{ Root, Source, Identity, ID, Base, Phase, Ready string }
	if raw := os.Getenv("DK_COMMIT_PLANNING_DEATH_CHILD"); raw != "" {
		var in input
		if e := json.Unmarshal([]byte(raw), &in); e != nil {
			t.Fatal(e)
		}
		w := &Workspace{root: in.Root, source: in.Source, identity: in.Identity, id: in.ID}
		scope := commitScope(in.Base)
		scope.PlanningFault = func(phase string, p CommitPlan) error {
			if phase == in.Phase {
				raw, e := json.Marshal(p)
				if e != nil {
					return e
				}
				// Publish complete JSON before the readiness pathname becomes visible.
				if e = storage.Atomic(in.Ready, raw); e != nil {
					return e
				}
				for {
					time.Sleep(time.Second)
				}
			}
			return nil
		}
		_, e := w.PlanRewrite(context.Background(), scope, planningRewriteGroups(), value.Hash([]byte("original planning permit")), commitAllow)
		t.Fatal("child did not stop during planning", e)
		return
	}
	for _, phase := range []string{"after-plan-pointer", "after-before-ref"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info := acceptedRewritePlanningFixture(t)
			ready := filepath.Join(t.TempDir(), "ready")
			raw, _ := json.Marshal(input{w.root, w.source, w.identity, w.id, info.Base, phase, ready})
			cmd := exec.Command(os.Args[0], "-test.run=^TestCommitRewritePlanningProcessDeathRecovery$")
			cmd.Env = append(os.Environ(), "DK_COMMIT_PLANNING_DEATH_CHILD="+string(raw))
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
			var original CommitPlan
			for {
				raw, e := os.ReadFile(ready)
				if e == nil {
					if e = json.Unmarshal(raw, &original); e != nil {
						t.Fatal(e)
					}
					break
				}
				if time.Now().After(deadline) {
					waitErr, output := stopPlanningChild(cmd, &logs)
					joined = true
					t.Fatal("child did not reach planning window", waitErr, output)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if e := cmd.Process.Kill(); e != nil {
				t.Fatal(e)
			}
			waitErr := cmd.Wait()
			joined = true
			var exit *exec.ExitError
			if !errors.As(waitErr, &exit) {
				t.Fatal("child did not report death", waitErr)
			}
			status, ok := exit.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
				t.Fatal("expected real SIGKILL", waitErr)
			}
			t.Logf("killed native child pid=%d phase=%s signal=%s plan=%s", cmd.Process.Pid, phase, status.Signal(), original.ID)
			record, e := w.load()
			if e != nil || record.Commit != original.ID {
				t.Fatal("durable plan pointer changed", e)
			}
			saved, e := w.loadCommit(original.ID)
			if e != nil || !value.Equal(saved.Plan, original) {
				t.Fatal("durable plan changed", e)
			}
			for _, suffix := range []string{"before", "after"} {
				expected := original.OriginalHead
				if suffix == "after" {
					expected = original.After.Head
				}
				absent, e := rewriteRecoveryRefMissing(ctx, info.Directory, rewriteRecoveryRef(original, suffix), expected)
				shouldMiss := phase == "after-plan-pointer" || suffix == "after"
				if e != nil || absent != shouldMiss {
					t.Fatal("did not interrupt actual incomplete ref installation", suffix, absent, e)
				}
			}
			p, state, e := w.ReconcileCommits(ctx)
			if e != nil || state != "prepared" || !value.Equal(p, original) {
				t.Fatal("original planning identity not recovered", state, e)
			}
			if got := gitWorkspace(t, info.Directory, "rev-parse", "HEAD"); got != original.Before.Head {
				t.Fatal("recovery moved source HEAD", got)
			}
			if _, e = w.Recover(ctx); e != nil {
				t.Fatal(e)
			}
			if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
				t.Fatal("same recovered plan did not apply", e)
			}
			if got := gitWorkspace(t, info.Directory, "rev-list", "--count", info.Base+"..HEAD"); got != "2" {
				t.Fatal("split commits duplicated", got)
			}
			p, state, e = w.ReconcileCommits(ctx)
			if e != nil || state != "applied" || !value.Equal(p, original) {
				t.Fatal("applied original plan changed", state, e)
			}
		})
	}
}

func TestCommitRewriteIncompletePlanningRejectsLostRetainedIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info := acceptedRewritePlanningFixture(t)
	scope := commitScope(info.Base)
	scope.PlanningFault = func(phase string, _ CommitPlan) error {
		if phase == "after-before-ref" {
			return errors.New("lost planning response")
		}
		return nil
	}
	p, e := w.PlanRewrite(ctx, scope, planningRewriteGroups(), value.Hash([]byte("original planning permit")), commitAllow)
	if e == nil || p.ID == "" {
		t.Fatal("actual incomplete planning window not reached", e)
	}
	if e = os.Remove(w.commitIndexPath(p.IndexAfter)); e != nil {
		t.Fatal(e)
	}
	_, state, e := w.ReconcileCommits(ctx)
	if e == nil || state != "uncertain" {
		t.Fatal("lost retained index guessed", state, e)
	}
	absent, e := rewriteRecoveryRefMissing(ctx, info.Directory, rewriteRecoveryRef(p, "after"), p.After.Head)
	if e != nil || !absent {
		t.Fatal("missing proof installed candidate pin", absent, e)
	}
	if got := gitWorkspace(t, info.Directory, "rev-parse", "HEAD"); got != p.Before.Head {
		t.Fatal("lost proof changed HEAD", got)
	}
}

// Wait joins os/exec's output copy before diagnostics read its buffer.
func stopPlanningChild(cmd *exec.Cmd, logs *bytes.Buffer) (error, string) {
	_ = cmd.Process.Kill()
	e := cmd.Wait()
	return e, logs.String()
}
func TestCommitPlanningTimeoutJoinsDiagnosticWriter(t *testing.T) {
	if ready := os.Getenv("DK_COMMIT_PLANNING_DIAGNOSTIC_CHILD"); ready != "" {
		_, _ = os.Stderr.WriteString("planning failure diagnostic\n")
		if e := storage.Atomic(ready, []byte("started")); e != nil {
			t.Fatal(e)
		}
		for {
			_, _ = os.Stderr.WriteString(strings.Repeat("diagnostic ", 1000))
			time.Sleep(time.Millisecond)
		}
	}
	t.Parallel()
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestCommitPlanningTimeoutJoinsDiagnosticWriter$")
	cmd.Env = append(os.Environ(), "DK_COMMIT_PLANNING_DIAGNOSTIC_CHILD="+ready)
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	joined := false
	defer func() {
		if !joined {
			_, _ = stopPlanningChild(cmd, &logs)
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, e := os.Stat(ready); e == nil {
			break
		}
		if time.Now().After(deadline) {
			e, output := stopPlanningChild(cmd, &logs)
			joined = true
			t.Fatal("diagnostic child not ready", e, output)
		}
		time.Sleep(10 * time.Millisecond)
	}
	e, output := stopPlanningChild(cmd, &logs)
	joined = true
	var exit *exec.ExitError
	if !errors.As(e, &exit) {
		t.Fatal("child was not killed", e)
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatal("expected real SIGKILL", e)
	}
	if !strings.Contains(output, "planning failure diagnostic") {
		t.Fatal("joined diagnostics missing")
	}
	t.Logf("joined diagnostic writer pid=%d signal=%s bytes=%d", cmd.Process.Pid, status.Signal(), len(output))
}
