package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/decisions"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestManagedImplementationOrdinaryModeRecoveryAndOwnershipGap(t *testing.T) {
	t.Parallel()
	for _, gap := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-ownership", true: "after-ownership"}[gap], func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			f.effects = []fileEffect{allImplementationEffects()[4]}
			f.fault = func(point string) error {
				if point == "after-application" {
					return errors.New("lost task observation")
				}
				return nil
			}
			if out, err := f.execute(); err == nil || out.Complete {
				t.Fatal(out, err)
			}
			rows, err := f.store.SourceEdits("")
			if err != nil || len(rows) != 1 || rows[0]["observation"] != nil {
				t.Fatal(rows, err)
			}
			intent := value.Obj(value.Obj(rows[0]["envelope"])["intent"])
			before := value.Obj(value.Obj(intent["before"])["mode.go"])
			after := value.Obj(value.Obj(intent["after"])["mode.go"])
			if !value.Equal(before["mode"], 0644) || !value.Equal(after["mode"], 0600) || before["sha256"] != after["sha256"] {
				t.Fatal("mode intent lost exact before/after", intent)
			}
			if gap {
				var a, b gitstate.WorkspaceSnapshot
				raw, _ := json.Marshal(intent["workspace_before"])
				if err = json.Unmarshal(raw, &a); err != nil {
					t.Fatal(err)
				}
				raw, _ = json.Marshal(intent["workspace_after"])
				if err = json.Unmarshal(raw, &b); err != nil {
					t.Fatal(err)
				}
				if err = f.workspace.AcceptOwned(context.Background(), a, b, []string{"mode.go"}); err != nil {
					t.Fatal(err)
				}
			}
			fresh := *f.runtime
			if err = fresh.ReconcileImplementationEffects(context.Background()); err != nil {
				t.Fatal(err)
			}
			rows, err = f.store.SourceEdits("")
			if err != nil || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
				t.Fatal(rows, err)
			}
			original, _ := f.store.Read()
			if err = fresh.ReconcileImplementationEffects(context.Background()); err != nil {
				t.Fatal(err)
			}
			retained, _ := f.store.Read()
			if !value.Equal(original, retained) || f.calls != 1 {
				t.Fatal("read recovery replayed or changed originals")
			}
			info, err := f.workspace.Recover(context.Background())
			if err != nil || !value.Equal(info.Owned, []string{"mode.go"}) {
				t.Fatal(info, err)
			}
			// Full ordinary modes now survive controller restart and remain foreign when changed.
			if err = os.Chmod(filepath.Join(f.directory, "mode.go"), 0640); err != nil {
				t.Fatal(err)
			}
			if err = f.workspace.Check(context.Background(), "acceptance"); err == nil {
				t.Fatal("foreign ordinary mode accepted")
			}
			observed, _ := os.Stat(filepath.Join(f.directory, "mode.go"))
			if observed.Mode().Perm() != 0640 {
				t.Fatal("foreign mode rolled back")
			}
		})
	}
}

// The child test process owns its umask; parallel tests in this process never
// observe a changed process-wide setting. The same race-instrumented binary runs.
func TestManagedImplementationRestrictiveUmask(t *testing.T) {
	if os.Getenv("DK_TEST_IMPLEMENTATION_UMASK") != "child" {
		// This isolated child includes the whole-development native fixture. Run
		// it before the package parallel wave, as that fixture does directly;
		// its existing 30/45/55/60-second bounds and child concurrency stay intact.
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := implementationUmaskCommand(ctx, "-test.run=^TestManagedImplementationRestrictiveUmask$", "-test.timeout=55s", "-test.v")
		defer stopImplementationChild(cmd)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated umask regression: %v\n%s", err, output)
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	t.Run("development", TestDevelopmentControllerManagedImplementationChildAllKindsAndRestart)
	for _, kind := range []string{"add", "rename"} {
		t.Run(kind, func(t *testing.T) {
			f := newImplementationFixture(t)
			effect := allImplementationEffects()[0]
			if kind == "rename" {
				effect = allImplementationEffects()[3]
			}
			effect.Path = "nested/deeper/created.go"
			f.effects = []fileEffect{effect}
			f.fault = func(point string) error {
				if point == "after-application" {
					return errors.New("interrupted before receipt")
				}
				return nil
			}
			if out, err := f.executeContext(ctx); err == nil || out.Complete {
				t.Fatal(out, err)
			}
			for _, path := range []string{"nested", "nested/deeper"} {
				info, err := os.Stat(filepath.Join(f.directory, path))
				if err != nil || info.Mode().Perm() != 0755 {
					t.Fatal("incorrect created parent mode", path, info, err)
				}
			}
			if err := f.runtime.ReconcileImplementationEffects(ctx); err != nil {
				t.Fatal(err)
			}
			before, _ := f.store.Read()
			if err := f.runtime.ReconcileImplementationEffects(ctx); err != nil {
				t.Fatal(err)
			}
			after, _ := f.store.Read()
			if !value.Equal(before, after) || f.calls != 1 {
				t.Fatal("restrictive-umask effect replayed")
			}
			rows, err := f.store.SourceEdits("")
			if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
				t.Fatal(rows, err)
			}
			if _, err = f.workspace.Recover(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedImplementationForeignParentsRemainUncertain(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"mode", "extra-directory", "existing-parent", "replaced-parent"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			f := newImplementationFixture(t)
			f.effects = []fileEffect{allImplementationEffects()[0]}
			f.fault = func(point string) error {
				if damage == "replaced-parent" && point == "after-parent-opened" {
					if err := os.Rename(filepath.Join(f.directory, "new"), filepath.Join(t.TempDir(), "original-parent")); err != nil {
						return err
					}
					return os.Mkdir(filepath.Join(f.directory, "new"), 0700)
				}
				if damage == "existing-parent" && point == "after-intent" {
					return os.Mkdir(filepath.Join(f.directory, "new"), 0700)
				}
				if point != "after-application" {
					return nil
				}
				if damage == "mode" {
					return os.Chmod(filepath.Join(f.directory, "new"), 0700)
				}
				if damage == "extra-directory" {
					return os.Mkdir(filepath.Join(f.directory, "foreign"), 0755)
				}
				return nil
			}
			if out, err := f.execute(); err == nil || out.Complete {
				t.Fatal(out, err)
			}
			if err := f.runtime.ReconcileImplementationEffects(context.Background()); err == nil {
				t.Fatal("foreign parent accepted")
			}
			rows, err := f.store.SourceEdits("")
			if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "uncertain" {
				t.Fatal(rows, err)
			}
			if damage != "extra-directory" {
				info, err := os.Stat(filepath.Join(f.directory, "new"))
				if err != nil || info.Mode().Perm() != 0700 {
					t.Fatal("foreign parent mode changed", info, err)
				}
			}
		})
	}
}

func TestDevelopmentManagedAlternativesGoverningFreshness(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"ancestor", "selected-decision", "unrelated-decision", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			f.implement = true
			f.bound = true
			f.policy = implementationUnrelatedPolicy()
			var ancestor string
			f.beforeDevelop = func(r *Runtime) {
				if ancestor != "" {
					return
				}
				ancestor = filepath.Join(filepath.Dir(r.Directory), "AGENTS.md")
				if err := os.WriteFile(ancestor, []byte("Preserve parser bytes.\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			status, err := f.run(nil)
			if err != nil || issueAlternativesReport(status)["prerequisite"] != "draft" {
				t.Fatal(status, err)
			}
			proof, err := f.last.developmentProof(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			original := value.MustDigest(proof)
			switch change {
			case "ancestor":
				if err = os.WriteFile(ancestor, []byte("Preserve parser bytes and callback order.\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "selected-decision", "unrelated-decision":
				store, err := f.last.decisionStore()
				if err != nil {
					t.Fatal(err)
				}
				if _, err = store.Capture(context.Background(), decisions.Source{ID: "new-guidance", Kind: "user", Author: "user:fixture", CheckedAt: "2026-12-15T00:00:00Z"}, []byte("Preserve parser callback order")); err != nil {
					t.Fatal(err)
				}
				clause := decisions.Clause{RepositoryWide: true}
				if change == "unrelated-decision" {
					clause = decisions.Clause{RepositoryWide: true, Branches: []string{"unrelated-branch"}}
				}
				d := decisions.Decision{ID: "new-guidance", Revision: 1, Constraint: "Preserve parser callback order", Rationale: "Callers observe ordering", UnsafeSimplification: "Swap callbacks", Consequence: "Wrong parser order", Scope: decisions.Scope{Statement: "parser ordering", Clauses: []decisions.Clause{clause}}, Status: "provisional", Sources: []string{"new-guidance"}, DiscoveredAt: "2026-12-15T00:00:00Z"}
				if _, err = store.PutDecision(context.Background(), "", d); err != nil {
					t.Fatal(err)
				}
				if _, err = store.Update(context.Background(), "", func(c *decisions.Catalog) error { c.Coverage.Candidates[d.ID] = "accepted"; return nil }); err != nil {
					t.Fatal(err)
				}
			}
			status, err = f.run(&tasks.Continuation{})
			if err != nil {
				t.Fatal(status, err)
			}
			valid := change == "unchanged" || change == "unrelated-decision"
			if (issueAlternativesReport(status)["prerequisite"] == "draft") != valid || f.calls[f.id+"/implementation"] != 1 {
				t.Fatal("stale release or valid reuse lost", change, status, f.calls)
			}
			retained, err := f.last.developmentProof(context.Background())
			if err != nil || value.MustDigest(retained) != original {
				t.Fatal("freshness rewrote historical design", retained, err)
			}
			for _, name := range []string{"assessment", "comparison-0", "selection-0"} {
				if f.calls[f.id+"/issue-alternatives/"+name] != 1 {
					t.Fatal("freshness replayed alternatives without refresh", f.calls)
				}
			}
		})
	}
}

func TestImplementationWriteRoleRemainsRequired(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	r := Runtime{Directory: directory}
	for _, role := range []string{"", "reviewer", "coding"} {
		request := Request{Role: role}
		if _, err := r.RepositoryToolsContext(context.Background(), true, request); err == nil {
			t.Fatal("runtime admitted role", role)
		}
		// The context-free legacy helper permits an unspecified role; production
		// Runtime admission above and managed capabilities require it explicitly.
		if _, err := ScopedRepositoryTools(directory, true, request); role != "" && err == nil {
			t.Fatal("SDK admitted role", role)
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil || len(entries) != 0 {
		t.Fatal("denied role changed source", entries, err)
	}
}

func TestDevelopmentGoverningChangeBeforeAcceptanceAndEffect(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"assessment-result", "after-intent", "after-application"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			f := newIssueAlternativeFixture(t)
			f.implement = true
			f.policy = implementationUnrelatedPolicy()
			f.implementationEffects = []fileEffect{allImplementationEffects()[0]}
			var ancestor string
			changed := false
			mutate := func() error {
				changed = true
				return os.WriteFile(ancestor, []byte("Preserve callback order too.\n"), 0600)
			}
			f.beforeDevelop = func(r *Runtime) {
				ancestor = filepath.Join(filepath.Dir(r.Directory), "AGENTS.md")
				if err := os.WriteFile(ancestor, []byte("Preserve bytes.\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if point == "assessment-result" {
					sdk := r.Engine.Worker.(*ManagedWorker).Worker.(*SDKWorker)
					backend := sdk.Backend
					sdk.Backend = leafBackend(func(ctx context.Context, native agents.Request) (agents.Response, error) {
						response, err := backend.Run(ctx, native, nil)
						payload, parseErr := value.Object([]byte(native.Prompt[strings.IndexByte(native.Prompt, '{'):]))
						if parseErr != nil {
							return response, parseErr
						}
						if strings.HasSuffix(value.String(payload["assignment"]), "/assessment") {
							err = errors.Join(err, mutate())
						}
						return response, err
					})
				}
			}
			f.implementationFault = func(at string) error {
				if at == point && !changed {
					return mutate()
				}
				return nil
			}
			status, err := f.run(nil)
			if err != nil || !changed {
				t.Fatal(status, err, changed)
			}
			if issueAlternativesReport(status)["prerequisite"] == "draft" {
				t.Fatal("changed governing evidence released completion", status)
			}
			if point == "assessment-result" {
				if f.calls[f.id+"/issue-alternatives/comparison-0"] != 0 || f.calls[f.id+"/implementation"] != 0 {
					t.Fatal("stale stage released dependent work", f.calls)
				}
				if proof, err := f.last.developmentProof(context.Background()); err != nil || proof != nil {
					t.Fatal("stale alternatives retained", proof, err)
				}
				return
			}
			rows, err := f.last.Effects.SourceEdits("")
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			want := "not-applied"
			if point == "after-application" {
				want = "applied"
			}
			if value.Obj(rows[0]["observation"])["disposition"] != want {
				t.Fatal("authority freshness rewrote historical effect", rows, want)
			}
			_, statErr := os.Stat(filepath.Join(f.last.Directory, "new/created.go"))
			if point == "after-intent" && !errors.Is(statErr, os.ErrNotExist) || point == "after-application" && statErr != nil {
				t.Fatal("effect before/after fact lost", statErr)
			}
		})
	}
}

func TestDevelopmentOwnedOutputsDoNotHideNewApplicableEvidence(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"decision", "knowledge"} {
		for _, point := range []string{"after-intent", "after-application"} {
			t.Run(kind+"/"+point, func(t *testing.T) {
				t.Parallel()
				f := newIssueAlternativeFixture(t)
				f.implement = true
				f.bound = true
				f.policy = implementationUnrelatedPolicy()
				f.implementationEffects = []fileEffect{allImplementationEffects()[0]}
				changed := false
				f.implementationFault = func(at string) error {
					if at != point || changed {
						return nil
					}
					changed = true
					store, err := f.last.decisionStore()
					if err != nil {
						return err
					}
					if kind == "knowledge" {
						saveWorkflowKnowledge(t, store, workflowKnowledge(t, store, "new-created-path", "new/created.go"))
						return nil
					}
					if _, err = store.Capture(context.Background(), decisions.Source{ID: "new-created-path", Kind: "user", Author: "user:fixture", CheckedAt: "2026-12-15T00:00:00Z"}, []byte("Preserve created parser callback order")); err != nil {
						return err
					}
					d := decisions.Decision{ID: "new-created-path", Revision: 1, Constraint: "Preserve created parser callback order", Rationale: "Callers observe ordering", UnsafeSimplification: "Swap callbacks", Consequence: "Wrong parser order", Scope: decisions.Scope{Statement: "created parser", Clauses: []decisions.Clause{{Paths: []decisions.Selector{{Kind: "file", Path: "new/created.go"}}}}}, Status: "provisional", Sources: []string{"new-created-path"}, DiscoveredAt: "2026-12-15T00:00:00Z"}
					if _, err = store.PutDecision(context.Background(), "", d); err != nil {
						return err
					}
					_, err = store.Update(context.Background(), "", func(c *decisions.Catalog) error { c.Coverage.Candidates[d.ID] = "accepted"; return nil })
					return err
				}
				status, err := f.run(nil)
				if err != nil || !changed || issueAlternativesReport(status)["prerequisite"] == "draft" {
					t.Fatal("new applicable evidence hidden", status, err, changed)
				}
				rows, err := f.last.Effects.SourceEdits("")
				if err != nil || len(rows) != 1 {
					t.Fatal(rows, err)
				}
				want := "not-applied"
				if point == "after-application" {
					want = "applied"
				}
				if value.Obj(rows[0]["observation"])["disposition"] != want {
					t.Fatal("governing change rewrote original effect fact", rows, want)
				}
				if f.calls[f.id+"/implementation"] != 1 || f.calls[f.id+"/issue-alternatives/assessment"] != 1 {
					t.Fatal("governing change replayed native work", f.calls)
				}
			})
		}
	}
}

func implementationUmaskCommand(ctx context.Context, args ...string) *exec.Cmd {
	argv := append([]string{"-c", `umask 077; exec "$@"`, "sh", os.Args[0]}, args...)
	command := exec.CommandContext(ctx, "sh", argv...)
	command.Env = append(os.Environ(), "DK_TEST_IMPLEMENTATION_UMASK=child")
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.WaitDelay = time.Second
	command.Cancel = func() error { return stopImplementationChild(command) }
	return command
}
func stopImplementationChild(command *exec.Cmd) error {
	if command.Process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

func TestImplementationUmaskCancellationKillsAndJoins(t *testing.T) {
	if root := os.Getenv("DK_TEST_IMPLEMENTATION_STALL"); root != "" {
		child := exec.Command("sleep", "60")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		defer child.Wait()
		if err := os.WriteFile(filepath.Join(root, "ready"), []byte(strconv.Itoa(child.Process.Pid)), 0600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		return
	}
	t.Parallel()
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := implementationUmaskCommand(ctx, "-test.run=^TestImplementationUmaskCancellationKillsAndJoins$", "-test.timeout=9s")
	command.Env = append(command.Env, "DK_TEST_IMPLEMENTATION_STALL="+root)
	defer stopImplementationChild(command)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			if _, err := os.Stat(filepath.Join(root, "ready")); err == nil {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	output, err := command.CombinedOutput()
	cancel()
	<-joined
	if err == nil || command.ProcessState == nil {
		t.Fatal("cancellation did not kill and join child", err, string(output))
	}
	marker, readErr := os.ReadFile(filepath.Join(root, "ready"))
	if readErr != nil {
		t.Fatal("child never reached stall", readErr, string(output))
	}
	pid, parseErr := strconv.Atoi(string(marker))
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	alive, observeErr := projectFixtureWaitStopped(time.Second, func() (bool, error) { return projectFixtureChildRunning(pid, syscall.Kill, os.ReadFile) })
	if observeErr != nil || alive {
		t.Fatal("umask descendant survived bounded cancellation", pid, alive, observeErr)
	}
	if err = syscall.Kill(command.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatal("parent did not reap umask child", err)
	}
}
