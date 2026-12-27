package gitstate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func integrationFixture(t *testing.T) (*Workspace, string, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	git := func(args ...string) string {
		b, e := tasks.Git(ctx, dir, args...)
		if e != nil {
			t.Fatal(args, e)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "--quiet")
	for _, p := range []string{"a", "b", "foreign"} {
		if e := os.WriteFile(filepath.Join(dir, p), []byte(p+"\n"), 0644); e != nil {
			t.Fatal(e)
		}
	}
	git("add", ".")
	git("-c", "user.name=Original", "-c", "user.email=original@example.invalid", "commit", "--quiet", "-m", "Original\n\nSigned-off-by: Original <original@example.invalid>")
	base := git("rev-parse", "HEAD")
	w, e := PrepareWorkspace(ctx, storage.Locations{Home: t.TempDir()}, strings.Repeat("e", 32), dir, value.Hash([]byte(t.Name())))
	if e != nil {
		t.Fatal(e)
	}
	info, e := w.Recover(ctx)
	if e != nil {
		t.Fatal(e)
	}
	return w, info.Directory, base
}
func integrationExternal(t *testing.T, w *Workspace, base, path, content string) string {
	t.Helper()
	ctx := context.Background()
	r, e := w.load()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tasks.Git(ctx, r.Source, "checkout", "--quiet", "--detach", base); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(r.Source, path), []byte(content), 0644); e != nil {
		t.Fatal(e)
	}
	for _, args := range [][]string{{"add", "--", path}, {"-c", "user.name=Foreign Author", "-c", "user.email=foreign@example.invalid", "commit", "--quiet", "-m", "External change\n\nCo-authored-by: Peer <peer@example.invalid>"}} {
		if _, e = tasks.Git(ctx, r.Source, args...); e != nil {
			t.Fatal(e)
		}
	}
	head, e := Resolve(ctx, r.Source, "HEAD", "commit")
	if e != nil {
		t.Fatal(e)
	}
	return head
}
func integrationSource(head, target string) IntegrationSource {
	return IntegrationSource{head, target, value.Hash([]byte(head + target))}
}
func integrationAllow(context.Context, IntegrationPlan, string) error { return nil }
func TestIntegrationFastForwardPreservesForeignDirtyIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	head := integrationExternal(t, w, base, "a", "external\n")
	if e := os.WriteFile(filepath.Join(dir, "foreign"), []byte("staged foreign\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := tasks.Git(ctx, dir, "add", "foreign"); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "foreign"), []byte("unstaged foreign\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "untracked"), []byte("foreign untracked"), 0600); e != nil {
		t.Fatal(e)
	}
	before, e := InspectWorkspace(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
	if e != nil {
		t.Fatal(e)
	}
	if plan.Commit != head {
		t.Fatal(plan)
	}
	result, e := w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil)
	if e != nil {
		t.Fatal(result, e)
	}
	after, e := InspectWorkspace(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"foreign", "untracked"} {
		if !value.Equal(before.Files[p], after.Files[p]) || before.Staged[p] != after.Staged[p] {
			t.Fatal("foreign changed", p, before, after)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a")); string(b) != "external\n" {
		t.Fatal(string(b))
	}
	if e = w.CheckSourceOwnership(ctx, []string{"foreign"}); e == nil {
		t.Fatal("preserved foreign stage became write ownership")
	}
	if e = w.CheckSourceOwnership(ctx, []string{"untracked"}); e == nil {
		t.Fatal("preserved untracked file became write ownership")
	}
	if e = w.CheckSourceOwnership(ctx, []string{"b"}); e != nil {
		t.Fatal("unrelated clean file lost eligibility", e)
	}
	if e = w.Check(ctx, "editing"); e != nil {
		t.Fatal(e)
	}
	if _, e = w.Recover(ctx); e != nil {
		t.Fatal(e)
	}
}
func TestIntegrationCompatibleDivergenceAndOwnedDirty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	ours := integrationExternal(t, w, base, "b", "committed ours\n")
	initial, e := w.PlanIntegration(ctx, integrationSource(ours, base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, initial.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	head := integrationExternal(t, w, base, "a", "external\n")
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "b"), []byte("owned dirty\n"), 0644); e != nil {
		t.Fatal(e)
	}
	after, e := inspectWorkspaceWithModes(ctx, dir, &before)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.AcceptOwned(ctx, before, after, []string{"b"}); e != nil {
		t.Fatal(e)
	}
	plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "b")); string(b) != "owned dirty\n" {
		t.Fatal(string(b))
	}
	if b, e := tasks.Git(ctx, dir, "show", "HEAD:b"); e != nil || string(b) != "committed ours\n" {
		t.Fatal("dirty bytes were committed", string(b), e)
	}
	parents, e := tasks.Git(ctx, dir, "rev-list", "--parents", "-n", "1", "HEAD")
	if e != nil || len(strings.Fields(string(parents))) != 3 {
		t.Fatal("fixture did not integrate genuine committed divergence", string(parents), e)
	}
	for _, ancestor := range []string{ours, head} {
		if _, e = tasks.Git(ctx, dir, "merge-base", "--is-ancestor", ancestor, "HEAD"); e != nil {
			t.Fatal(e)
		}
	}
	if e = w.Check(ctx, "editing"); e != nil {
		t.Fatal(e)
	}
}
func TestIntegrationConflictRetainsOriginalBlobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	head := integrationExternal(t, w, base, "a", "external\n")
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "a"), []byte("owned conflicting\n"), 0644); e != nil {
		t.Fatal(e)
	}
	after, e := InspectWorkspace(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.AcceptOwned(ctx, before, after, []string{"a"}); e != nil {
		t.Fatal(e)
	}
	plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
	var conflict *IntegrationConflictError
	if !errors.As(e, &conflict) || len(plan.Conflicts) != 1 {
		t.Fatal(plan, e)
	}
	c := plan.Conflicts[0]
	for _, item := range []struct {
		file IntegrationFile
		want string
	}{{c.Base, "a\n"}, {c.Ours, "owned conflicting\n"}, {c.Theirs, "external\n"}} {
		b, e := w.IntegrationContent(ctx, item.file)
		if e != nil || string(b) != item.want {
			t.Fatal(string(b), e, item.want)
		}
	}
	_, e = w.ReconcileIntegration(ctx)
	if !errors.As(e, &conflict) {
		t.Fatal(e)
	}
}
func TestIntegrationRecoveryRefAndReceiptWindows(t *testing.T) {
	t.Parallel()
	for _, point := range []string{"before-effects", "after-file:a", "after-index", "after-ref", "after-ownership"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, dir, base := integrationFixture(t)
			head := integrationExternal(t, w, base, "a", "external\n")
			plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
			if e != nil {
				t.Fatal(e)
			}
			_, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, func(stage string) error {
				if stage == point {
					return errors.New("injected interruption")
				}
				return nil
			})
			if e == nil {
				t.Fatal("fault missed")
			}
			result, e := w.ReconcileIntegration(ctx)
			switch point {
			case "before-effects":
				if e != nil || result.State != "not-applied" {
					t.Fatal(result, e)
				}
			case "after-ref", "after-ownership":
				if e != nil || result.State != "applied" {
					t.Fatal(result, e)
				}
				if e = w.Check(ctx, "editing"); e != nil {
					t.Fatal(e)
				}
			default:
				if e == nil || result.State != "uncertain" {
					t.Fatal(result, e)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(dir, "a")); point != "before-effects" && string(b) != "external\n" {
				t.Fatal(string(b))
			}
		})
	}
}

func TestIntegrationRepairUsesOriginalConflictAndPreservesDAG(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	head := integrationExternal(t, w, base, "a", "external\n")
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "a"), []byte("owned conflicting\n"), 0644); e != nil {
		t.Fatal(e)
	}
	after, e := InspectWorkspace(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.AcceptOwned(ctx, before, after, []string{"a"}); e != nil {
		t.Fatal(e)
	}
	source := integrationSource(head, base)
	plan, e := w.PlanIntegration(ctx, source)
	var conflict *IntegrationConflictError
	if !errors.As(e, &conflict) {
		t.Fatal(e)
	}
	if e = w.ResolveIntegrationConflicts(ctx, plan.ID, []IntegrationResolution{{Path: "a", Content: "both intended edits\n", Mode: 0644, Evidence: value.Hash([]byte("accepted original native outcome"))}}); e != nil {
		t.Fatal(e)
	}
	plan, e = w.PlanIntegration(ctx, source)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a")); string(b) != "both intended edits\n" {
		t.Fatal(string(b))
	}
	if _, e = tasks.Git(ctx, dir, "merge-base", "--is-ancestor", head, "HEAD"); e != nil {
		t.Fatal(e)
	}
	if _, e = w.Recover(ctx); e != nil {
		t.Fatal(e)
	}
}

func TestIntegrationAdvanceRequiresDisjointProvenReceiptChain(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"disjoint", "overlap", "unknown", "proof-loss", "other-task"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, dir, base := integrationFixture(t)
			before, e := w.Snapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			head := integrationExternal(t, w, base, "a", "external\n")
			plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
			if e != nil {
				t.Fatal(e)
			}
			if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e != nil {
				t.Fatal(e)
			}
			selected := []string{"b"}
			switch scenario {
			case "overlap":
				selected = []string{"a"}
			case "unknown":
				selected = nil
			case "proof-loss":
				r, e := w.load()
				if e != nil {
					t.Fatal(e)
				}
				if e = os.Remove(filepath.Join(w.root, "receipts", r.Receipt+".json")); e != nil {
					t.Fatal(e)
				}
			case "other-task":
				current, e := w.Snapshot(ctx)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(filepath.Join(dir, "foreign"), []byte("accepted other task\n"), 0644); e != nil {
					t.Fatal(e)
				}
				after, e := inspectWorkspaceWithModes(ctx, dir, &current)
				if e != nil {
					t.Fatal(e)
				}
				if e = w.AcceptOwned(ctx, current, after, []string{"foreign"}); e != nil {
					t.Fatal(e)
				}
			}
			after, paths, e := w.IntegrationAdvance(ctx, before, selected)
			if scenario == "disjoint" {
				if e != nil || after.Head != head || !value.Equal(paths, []string{"a"}) {
					t.Fatal(after, paths, e)
				}
			} else if e == nil {
				t.Fatal("unproven active generation accepted", scenario)
			}
		})
	}
}

func TestIntegrationRenameDeleteNewParentsModesAndForeignAliases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	r, e := w.load()
	if e != nil {
		t.Fatal(e)
	}
	git := func(args ...string) string {
		b, e := tasks.Git(ctx, r.Source, args...)
		if e != nil {
			t.Fatal(args, e)
		}
		return strings.TrimSpace(string(b))
	}
	git("checkout", "--quiet", "--detach", base)
	git("mv", "a", "renamed")
	git("rm", "b")
	if e = os.MkdirAll(filepath.Join(r.Source, "new", "nested"), 0755); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(r.Source, "new", "nested", "executable"), []byte("#!/bin/sh\n"), 0755); e != nil {
		t.Fatal(e)
	}
	git("add", ".")
	git("-c", "user.name=Foreign", "-c", "user.email=foreign@example.invalid", "commit", "--quiet", "-m", "Rename, delete and add\n\nCo-authored-by: Preserved <p@example.invalid>")
	head := git("rev-parse", "HEAD")
	if e = os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "foreign-hardlink")); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink("foreign", filepath.Join(dir, "foreign-symlink")); e != nil {
		t.Fatal(e)
	}
	plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{"a", "b"} {
		if _, e = os.Lstat(filepath.Join(dir, path)); !os.IsNotExist(e) {
			t.Fatal(path, e)
		}
	}
	for path, want := range map[string]string{"renamed": "a\n", "foreign-hardlink": "a\n", "foreign-symlink": "foreign\n", "new/nested/executable": "#!/bin/sh\n"} {
		bytes, e := os.ReadFile(filepath.Join(dir, path))
		if e != nil || string(bytes) != want {
			t.Fatal(path, string(bytes), e)
		}
	}
	info, e := os.Stat(filepath.Join(dir, "new/nested/executable"))
	if e != nil || info.Mode().Perm() != 0755 {
		t.Fatal(info, e)
	}
	if e = w.Check(ctx, "editing"); e != nil {
		t.Fatal(e)
	}
	if text, e := tasks.Git(ctx, dir, "show", "--no-patch", "--format=%an%n%B", head); e != nil || !strings.Contains(string(text), "Co-authored-by: Preserved") {
		t.Fatal(string(text), e)
	}
}

func TestIntegrationParentReplacementAndAliasesBlockBeforeEffects(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"replaced", "symlink"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, dir, base := integrationFixture(t)
			r, e := w.load()
			if e != nil {
				t.Fatal(e)
			}
			if e = os.Mkdir(filepath.Join(r.Source, "nested"), 0755); e != nil {
				t.Fatal(e)
			}
			head := integrationExternal(t, w, base, "nested/file", "external\n")
			plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
			if e != nil {
				t.Fatal(e)
			}
			if scenario == "symlink" {
				if e = os.Symlink(t.TempDir(), filepath.Join(dir, "nested")); e != nil {
					t.Fatal(e)
				}
			} else {
				// Originally absent parents are also pinned; an outside writer may not
				// introduce one between planning and dispatch.
				if e = os.Mkdir(filepath.Join(dir, "nested"), 0755); e != nil {
					t.Fatal(e)
				}
			}
			if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e == nil {
				t.Fatal("changed parent accepted")
			}
			if got, e := Resolve(ctx, dir, "HEAD", "commit"); e != nil || got != base {
				t.Fatal(got, e)
			}
			if _, e = os.Stat(filepath.Join(dir, "nested", "file")); !os.IsNotExist(e) {
				t.Fatal(e)
			}
		})
	}
}

func TestIntegrationOwnedStageAndFullModeStayUncommitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "b"), []byte("owned stage\n"), 0644); e != nil {
		t.Fatal(e)
	}
	if _, e = tasks.Git(ctx, dir, "add", "b"); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "b"), []byte("owned working\n"), 0644); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(filepath.Join(dir, "b"), 0600); e != nil {
		t.Fatal(e)
	}
	after, e := InspectWorkspace(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	mode := uint32(0600)
	state := after.Files["b"]
	state.Mode = &mode
	after.Files["b"] = state
	if e = w.AcceptOwned(ctx, before, after, []string{"b"}); e != nil {
		t.Fatal(e)
	}
	head := integrationExternal(t, w, base, "a", "external\n")
	plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	for revision, want := range map[string]string{":b": "owned stage\n", "HEAD:b": "b\n"} {
		bytes, e := tasks.Git(ctx, dir, "show", revision)
		if e != nil || string(bytes) != want {
			t.Fatal(revision, string(bytes), e)
		}
	}
	bytes, e := os.ReadFile(filepath.Join(dir, "b"))
	if e != nil || string(bytes) != "owned working\n" {
		t.Fatal(string(bytes), e)
	}
	info, e := os.Stat(filepath.Join(dir, "b"))
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, e)
	}
	if _, e = w.Recover(ctx); e != nil {
		t.Fatal(e)
	}
}

func TestIntegrationSpecialModeCannotBeSilentlyDropped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	head := integrationExternal(t, w, base, "a", "external\n")
	if e := os.Chmod(filepath.Join(dir, "a"), os.ModeSetuid|0644); e != nil {
		t.Fatal(e)
	}
	if _, e := w.PlanIntegration(ctx, integrationSource(head, base)); e == nil {
		t.Fatal("special mode was silently replaced")
	}
	bytes, e := os.ReadFile(filepath.Join(dir, "a"))
	if e != nil || string(bytes) != "a\n" {
		t.Fatal(string(bytes), e)
	}
}

func TestIntegrationSupersedesOriginalConflictAndResolvedRepair(t *testing.T) {
	t.Parallel()
	for _, resolved := range []bool{false, true} {
		t.Run(fmt.Sprint(resolved), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, dir, base := integrationFixture(t)
			before, e := w.Snapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(filepath.Join(dir, "a"), []byte("owned\n"), 0644); e != nil {
				t.Fatal(e)
			}
			after, e := InspectWorkspace(ctx, dir)
			if e != nil {
				t.Fatal(e)
			}
			if e = w.AcceptOwned(ctx, before, after, []string{"a"}); e != nil {
				t.Fatal(e)
			}
			head := integrationExternal(t, w, base, "a", "first foreign\n")
			original, e := w.PlanIntegration(ctx, integrationSource(head, base))
			var conflict *IntegrationConflictError
			if !errors.As(e, &conflict) {
				t.Fatal(e)
			}
			if resolved {
				if e = w.ResolveIntegrationConflicts(ctx, original.ID, []IntegrationResolution{{Path: "a", Content: "first proposal\n", Mode: 0644, Evidence: value.Hash([]byte("first original"))}}); e != nil {
					t.Fatal(e)
				}
			}
			newHead := integrationExternal(t, w, head, "a", "new foreign\n")
			if e = w.SupersedeUnappliedIntegration(ctx, original.ID); e != nil {
				t.Fatal(e)
			}
			old, e := w.loadIntegration(original.ID)
			if e != nil || old.State != "superseded" {
				t.Fatal(old.State, e)
			}
			if resolved && old.Resolutions["a"].Blob == "" {
				t.Fatal("old accepted proposal lost")
			}
			current, e := w.PlanIntegration(ctx, integrationSource(newHead, base))
			if !errors.As(e, &conflict) || current.ID == original.ID || current.Theirs != newHead {
				t.Fatal(current.ID, e)
			}
			if _, e = w.ReconcileIntegration(ctx); !errors.As(e, &conflict) {
				t.Fatal(e)
			}
			if bytes, e := os.ReadFile(filepath.Join(dir, "a")); e != nil || string(bytes) != "owned\n" {
				t.Fatal(string(bytes), e)
			}
		})
	}
}

func TestIntegrationRepairsWorkingAndIndexOriginalsIndependently(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "a"), []byte("owned stage\n"), 0644); e != nil {
		t.Fatal(e)
	}
	if _, e = tasks.Git(ctx, dir, "add", "a"); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "a"), []byte("owned working\n"), 0644); e != nil {
		t.Fatal(e)
	}
	after, e := InspectWorkspace(ctx, dir)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.AcceptOwned(ctx, before, after, []string{"a"}); e != nil {
		t.Fatal(e)
	}
	head := integrationExternal(t, w, base, "a", "external\n")
	source := integrationSource(head, base)
	ids := []string{}
	for _, kind := range []string{"working", "index"} {
		plan, e := w.PlanIntegration(ctx, source)
		var conflict *IntegrationConflictError
		if !errors.As(e, &conflict) || plan.ConflictKind != kind {
			t.Fatal(plan.ConflictKind, e)
		}
		ids = append(ids, plan.ID)
		mode := uint32(0644)
		if kind == "working" {
			mode = 0600
		}
		if e = w.ResolveIntegrationConflicts(ctx, plan.ID, []IntegrationResolution{{Path: "a", Content: "resolved " + kind + "\n", Mode: mode, Evidence: value.Hash([]byte(kind + " native original"))}}); e != nil {
			t.Fatal(e)
		}
	}
	plan, e := w.PlanIntegration(ctx, source)
	if e != nil || !value.Equal(plan.RepairHistory, ids) {
		t.Fatal(plan.RepairHistory, e)
	}
	if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	for rev, want := range map[string]string{":a": "resolved index\n", "HEAD:a": "external\n"} {
		bytes, e := tasks.Git(ctx, dir, "show", rev)
		if e != nil || string(bytes) != want {
			t.Fatal(rev, string(bytes), e)
		}
	}
	bytes, e := os.ReadFile(filepath.Join(dir, "a"))
	if e != nil || string(bytes) != "resolved working\n" {
		t.Fatal(string(bytes), e)
	}
	info, e := os.Stat(filepath.Join(dir, "a"))
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, e)
	}
	if _, e = w.Recover(ctx); e != nil {
		t.Fatal(e)
	}
}

func TestIntegrationRepairsCommittedHeadAndTargetIndependently(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	ours := integrationExternal(t, w, base, "a", "committed ours\n")
	initial, e := w.PlanIntegration(ctx, integrationSource(ours, base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, initial.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	head := integrationExternal(t, w, base, "a", "committed head\n")
	target := integrationExternal(t, w, base, "a", "committed target\n")
	source := integrationSource(head, target)
	ids := []string{}
	for _, kind := range []string{"head", "target"} {
		plan, e := w.PlanIntegration(ctx, source)
		var conflict *IntegrationConflictError
		if !errors.As(e, &conflict) || plan.ConflictKind != kind {
			t.Fatal(plan.ConflictKind, e)
		}
		ids = append(ids, plan.ID)
		mode := uint32(0644)
		if kind == "target" {
			mode = 0600
		}
		if e = w.ResolveIntegrationConflicts(ctx, plan.ID, []IntegrationResolution{{Path: "a", Content: "resolved " + kind + "\n", Mode: mode, Evidence: value.Hash([]byte(kind + " native original"))}}); e != nil {
			t.Fatal(e)
		}
	}
	plan, e := w.PlanIntegration(ctx, source)
	if e != nil || !value.Equal(plan.RepairHistory, ids) {
		t.Fatal(plan.RepairHistory, e)
	}
	if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	for _, ancestor := range []string{ours, head, target} {
		if _, e = tasks.Git(ctx, dir, "merge-base", "--is-ancestor", ancestor, "HEAD"); e != nil {
			t.Fatal(ancestor, e)
		}
	}
	if bytes, e := os.ReadFile(filepath.Join(dir, "a")); e != nil || string(bytes) != "resolved target\n" {
		t.Fatal(string(bytes), e)
	}
	info, e := os.Stat(filepath.Join(dir, "a"))
	if e != nil || info.Mode().Perm() != 0600 {
		t.Fatal("committed target repair mode lost", info, e)
	}
	originals, e := w.IntegrationRepairs(plan)
	if e != nil || len(originals) != 2 || originals[0].ConflictKind != "head" || originals[1].ConflictKind != "target" {
		t.Fatal(originals, e)
	}
	if _, e = w.Recover(ctx); e != nil {
		t.Fatal(e)
	}
}

func TestIntegrationRepairAggregateBoundAcrossRetainedPhases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	before, err := w.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"a", "b"} {
		if err = os.WriteFile(filepath.Join(dir, path), []byte("owned stage\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tasks.Git(ctx, dir, "add", "a", "b"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"a", "b"} {
		if err = os.WriteFile(filepath.Join(dir, path), []byte("owned working\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	after, err := InspectWorkspace(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.AcceptOwned(ctx, before, after, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	head := integrationExternal(t, w, base, "a", "external a\n")
	head = integrationExternal(t, w, head, "b", "external b\n")
	source := integrationSource(head, base)
	working, err := w.PlanIntegration(ctx, source)
	var conflict *IntegrationConflictError
	if !errors.As(err, &conflict) || working.ConflictKind != "working" || len(working.Conflicts) != 2 {
		t.Fatal("expected two working conflicts", err)
	}
	content := strings.Repeat("x", 4<<20)
	resolutions := []IntegrationResolution{}
	for _, path := range []string{"a", "b"} {
		resolutions = append(resolutions, IntegrationResolution{Path: path, Content: content, Mode: 0644, Evidence: value.Hash([]byte("original " + path))})
	}
	if err = w.ResolveIntegrationConflicts(ctx, working.ID, resolutions); err != nil {
		t.Fatal(err)
	}
	index, err := w.PlanIntegration(ctx, source)
	if !errors.As(err, &conflict) || index.ConflictKind != "index" || !value.Equal(index.RepairHistory, []string{working.ID}) {
		t.Fatal("expected separately retained index phase", err)
	}
	original, err := os.ReadFile(w.integrationPath(working.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(w.integrationPath(working.ID)); err != nil {
		t.Fatal(err)
	}
	if err = w.ResolveIntegrationConflicts(ctx, index.ID, resolutions); err == nil {
		t.Fatal("lost original proof renewed aggregate allowance")
	}
	if err = os.WriteFile(w.integrationPath(working.ID), original, 0600); err != nil {
		t.Fatal(err)
	}
	oversized := append([]IntegrationResolution(nil), resolutions...)
	oversized[0].Content += "x"
	if err = w.ResolveIntegrationConflicts(ctx, index.ID, oversized); err == nil || !strings.Contains(err.Error(), "bound") {
		t.Fatal("accepted aggregate 16MiB plus one byte", err)
	}
	retained, err := w.loadIntegration(index.ID)
	if err != nil || retained.State != "conflict" {
		t.Fatal("rejection changed original phase", err)
	}
	if _, err = w.ReconcileIntegration(ctx); !errors.As(err, &conflict) {
		t.Fatal("restart lost current original conflict", err)
	}
	// Exactly 16MiB across both phases remains admissible. Repeating the same
	// accepted second proposal must not charge its bytes a second time.
	for replay := 0; replay < 2; replay++ {
		if err = w.ResolveIntegrationConflicts(ctx, index.ID, resolutions); err != nil {
			t.Fatal("exact aggregate/replay", replay, err)
		}
	}
	final, err := w.PlanIntegration(ctx, source)
	if err != nil || !value.Equal(final.RepairHistory, []string{working.ID, index.ID}) {
		t.Fatal("exact aggregate plan", err)
	}
	if raw, err := os.ReadFile(w.integrationPath(working.ID)); err != nil || string(raw) != string(original) {
		t.Fatal("original accepted phase changed", err)
	}
}

func TestIntegrationPreservedFormerOwnedPathStaysForeignAcrossIntegrations(t *testing.T) {
	t.Parallel()
	for _, committedConflict := range []bool{false, true} {
		t.Run(fmt.Sprint(committedConflict), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, dir, base := integrationFixture(t)
			ours := integrationExternal(t, w, base, "a", "committed managed ancestor\n")
			initial, err := w.PlanIntegration(ctx, integrationSource(ours, base))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = w.ApplyIntegration(ctx, initial.ID, integrationAllow, nil); err != nil {
				t.Fatal(err)
			}
			before, err := w.Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(dir, "a"), []byte("accepted owned edit\n"), 0644); err != nil {
				t.Fatal(err)
			}
			after, err := inspectWorkspaceWithModes(ctx, dir, &before)
			if err != nil {
				t.Fatal(err)
			}
			if err = w.AcceptOwned(ctx, before, after, []string{"a"}); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(dir, "a"), []byte("foreign staged bytes\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err = tasks.Git(ctx, dir, "add", "a"); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(dir, "a"), []byte("foreign working bytes\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err = os.Chmod(filepath.Join(dir, "a"), 0600); err != nil {
				t.Fatal(err)
			}
			foreign, err := inspectWorkspaceWithModes(ctx, dir, &after)
			if err != nil {
				t.Fatal(err)
			}
			disjoint := integrationExternal(t, w, ours, "b", "disjoint foreign commit\n")
			first, err := w.PlanIntegration(ctx, integrationSource(disjoint, base))
			if err != nil || !value.Equal(first.ForeignPreserved, []string{"a"}) {
				t.Fatal("disjoint preservation", err)
			}
			if _, err = w.ApplyIntegration(ctx, first.ID, integrationAllow, nil); err != nil {
				t.Fatal(err)
			}
			r, err := w.load()
			if err != nil {
				t.Fatal(err)
			}
			receipt := r.Receipt
			if _, err = w.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			parent := disjoint
			if committedConflict {
				parent = base
			}
			overlap := integrationExternal(t, w, parent, "a", "later external a\n")
			plan, err := w.PlanIntegration(ctx, integrationSource(overlap, base))
			var conflict *IntegrationConflictError
			if err == nil || errors.As(err, &conflict) || !strings.Contains(err.Error(), "foreign") {
				t.Fatal("foreign path became write/semantic repair authority", plan.ConflictKind, err)
			}
			current, err := inspectWorkspaceWithModes(ctx, dir, &foreign)
			if err != nil || !value.Equal(current.Files["a"], foreign.Files["a"]) || current.Staged["a"] != foreign.Staged["a"] || current.Head != disjoint {
				t.Fatal("foreign bytes/index/mode/ref changed", err)
			}
			r, err = w.load()
			if err != nil || r.Receipt != receipt || r.Integration != first.ID {
				t.Fatal("restrictive outcome rewrote receipt history", err)
			}
			if err = w.CheckSourceOwnership(ctx, []string{"a"}); err == nil {
				t.Fatal("recovery lost foreign exclusion")
			}
			if _, err = tasks.Git(ctx, dir, "merge-base", "--is-ancestor", ours, "HEAD"); err != nil {
				t.Fatal(err)
			}
			if _, err = tasks.Git(ctx, dir, "cat-file", "-e", overlap+"^{commit}"); err != nil {
				t.Fatal("foreign commit lost", err)
			}
		})
	}
}

func TestIntegrationObjectFormatsPreserveOwnedAndConflictDeletion(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			for _, conflictDelete := range []bool{false, true} {
				t.Run(fmt.Sprint(conflictDelete), func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					source := t.TempDir()
					if _, err := tasks.Git(ctx, source, "init", "--quiet", "--object-format="+format); err != nil {
						t.Fatal(err)
					}
					for _, p := range []string{"a", "b"} {
						if err := os.WriteFile(filepath.Join(source, p), []byte(p+"\n"), 0644); err != nil {
							t.Fatal(err)
						}
					}
					for _, args := range [][]string{{"add", "."}, {"-c", "user.name=Original", "-c", "user.email=original@example.invalid", "commit", "--quiet", "-m", "Original"}} {
						if _, err := tasks.Git(ctx, source, args...); err != nil {
							t.Fatal(err)
						}
					}
					base, err := Resolve(ctx, source, "HEAD", "commit")
					if err != nil {
						t.Fatal(err)
					}
					w, err := PrepareWorkspace(ctx, storage.Locations{Home: t.TempDir()}, strings.Repeat("e", 32), source, value.Hash([]byte(t.Name())))
					if err != nil {
						t.Fatal(err)
					}
					info, err := w.Recover(ctx)
					if err != nil {
						t.Fatal(err)
					}
					dir := info.Directory
					before, err := w.Snapshot(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if err = os.Remove(filepath.Join(dir, "a")); err != nil {
						t.Fatal(err)
					}
					if !conflictDelete {
						if _, err = tasks.Git(ctx, dir, "add", "a"); err != nil {
							t.Fatal(err)
						}
					}
					after, err := InspectWorkspace(ctx, dir)
					if err != nil {
						t.Fatal(err)
					}
					if err = w.AcceptOwned(ctx, before, after, []string{"a"}); err != nil {
						t.Fatal(err)
					}
					path := "b"
					if conflictDelete {
						path = "a"
					}
					head := integrationExternal(t, w, base, path, "external change\n")
					sourcePin := integrationSource(head, base)
					plan, err := w.PlanIntegration(ctx, sourcePin)
					if conflictDelete {
						var conflict *IntegrationConflictError
						if !errors.As(err, &conflict) || plan.ConflictKind != "working" {
							t.Fatal("expected delete/modify original", err)
						}
						if err = w.ResolveIntegrationConflicts(ctx, plan.ID, []IntegrationResolution{{Path: "a", Delete: true, Evidence: value.Hash([]byte("original deletion proposal"))}}); err != nil {
							t.Fatal(err)
						}
						plan, err = w.PlanIntegration(ctx, sourcePin)
					}
					if err != nil {
						t.Fatal(err)
					}
					if _, err = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); err != nil {
						t.Fatal(err)
					}
					if _, err = os.Stat(filepath.Join(dir, "a")); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("owned deletion lost", err)
					}
					if !conflictDelete {
						if raw, err := tasks.Git(ctx, dir, "ls-files", "--", "a"); err != nil || len(raw) != 0 {
							t.Fatal("staged deletion lost", err)
						}
					}
					if _, err = tasks.Git(ctx, dir, "merge-base", "--is-ancestor", head, "HEAD"); err != nil {
						t.Fatal(err)
					}
					if _, err = w.Recover(ctx); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}

func TestIntegrationForeignChangeBlocksPendingOriginalRepair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	before, err := w.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "a"), []byte("owned original\n"), 0644); err != nil {
		t.Fatal(err)
	}
	after, err := InspectWorkspace(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.AcceptOwned(ctx, before, after, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	head := integrationExternal(t, w, base, "a", "external original\n")
	plan, err := w.PlanIntegration(ctx, integrationSource(head, base))
	var conflict *IntegrationConflictError
	if !errors.As(err, &conflict) {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "a"), []byte("later foreign bytes\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = w.CheckIntegrationRepairOwnership(ctx, plan.ID); err == nil {
		t.Fatal("foreign preimage dispatched original repair")
	}
	proposal := []IntegrationResolution{{Path: "a", Content: "resolution\n", Mode: 0644, Evidence: value.Hash([]byte("original repair"))}}
	if err = w.ResolveIntegrationConflicts(ctx, plan.ID, proposal); err == nil {
		t.Fatal("foreign preimage admitted original repair")
	}
	record, err := w.loadIntegration(plan.ID)
	if err != nil || record.State != "conflict" || len(record.Resolutions) != 0 {
		t.Fatal("failed proposal changed original", err)
	}
	if err = os.WriteFile(filepath.Join(dir, "a"), []byte("owned original\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = w.CheckIntegrationRepairOwnership(ctx, plan.ID); err != nil {
		t.Fatal("restored exact original blocked", err)
	}
	if err = w.ResolveIntegrationConflicts(ctx, plan.ID, proposal); err != nil {
		t.Fatal(err)
	}
}

func integrationTopologyFixture(t *testing.T, reverse bool) (*Workspace, string, string, string) {
	t.Helper()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	r, err := w.load()
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		out, e := tasks.Git(ctx, r.Source, args...)
		if e != nil {
			t.Fatal(args, e)
		}
		return strings.TrimSpace(string(out))
	}
	if reverse {
		git("rm", "a")
		if err = os.MkdirAll(filepath.Join(r.Source, "a", "nested"), 0755); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(r.Source, "a", "nested", "b"), []byte("original nested\n"), 0644); err != nil {
			t.Fatal(err)
		}
		git("add", ".")
		git("-c", "user.name=Original", "-c", "user.email=original@example.invalid", "commit", "--quiet", "-m", "Nested original")
		base = git("rev-parse", "HEAD")
		// Prepare a new managed checkout from the nested original.
		w, err = PrepareWorkspace(ctx, storage.Locations{Home: t.TempDir()}, strings.Repeat("f", 32), r.Source, value.Hash([]byte(t.Name())))
		if err != nil {
			t.Fatal(err)
		}
		info, e := w.Recover(ctx)
		if e != nil {
			t.Fatal(e)
		}
		dir = info.Directory
		git("rm", "-r", "a")
		if err = os.WriteFile(filepath.Join(r.Source, "a"), []byte("replacement file\n"), 0644); err != nil {
			t.Fatal(err)
		}
	} else {
		git("rm", "a")
		if err = os.MkdirAll(filepath.Join(r.Source, "a", "nested"), 0755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"b", "c"} {
			if err = os.WriteFile(filepath.Join(r.Source, "a", "nested", name), []byte(name+" replacement\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	git("add", ".")
	git("-c", "user.name=Foreign Author", "-c", "user.email=foreign@example.invalid", "commit", "--quiet", "-m", "External topology\n\nCo-authored-by: Peer <peer@example.invalid>")
	head := git("rev-parse", "HEAD")
	return w, dir, base, head
}

func TestIntegrationTrackedTopologyReplacement(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint("reverse=", reverse), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, dir, base, head := integrationTopologyFixture(t, reverse)
			ours := base
			if reverse {
				ours = integrationExternal(t, w, base, "b", "committed own branch\n")
				first, e := w.PlanIntegration(ctx, integrationSource(ours, base))
				if e != nil {
					t.Fatal(e)
				}
				if _, e = w.ApplyIntegration(ctx, first.ID, integrationAllow, nil); e != nil {
					t.Fatal(e)
				}
			}
			// Foreign index/working bytes and a separately owned dirty overlay
			// remain separate from the external topology commit.
			before, e := w.Snapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(filepath.Join(dir, "b"), []byte("owned staged\n"), 0600); e != nil {
				t.Fatal(e)
			}
			if _, e = tasks.Git(ctx, dir, "add", "b"); e != nil {
				t.Fatal(e)
			}
			if e = os.WriteFile(filepath.Join(dir, "b"), []byte("owned working\n"), 0600); e != nil {
				t.Fatal(e)
			}
			if e = os.Chmod(filepath.Join(dir, "b"), 0600); e != nil {
				t.Fatal(e)
			}
			after, e := inspectWorkspaceWithModes(ctx, dir, &before)
			if e != nil {
				t.Fatal(e)
			}
			if e = w.AcceptOwned(ctx, before, after, []string{"b"}); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(filepath.Join(dir, "foreign"), []byte("foreign staged\n"), 0600); e != nil {
				t.Fatal(e)
			}
			if _, e := tasks.Git(ctx, dir, "add", "foreign"); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(filepath.Join(dir, "foreign"), []byte("foreign unstaged\n"), 0600); e != nil {
				t.Fatal(e)
			}
			if e := os.WriteFile(filepath.Join(dir, "untracked"), []byte("foreign untracked\n"), 0600); e != nil {
				t.Fatal(e)
			}
			if e = os.Chmod(filepath.Join(dir, "foreign"), 0600); e != nil {
				t.Fatal(e)
			}
			originalIndex, e := tasks.Git(ctx, dir, "ls-files", "--stage", "-v", "--", "b", "foreign")
			if e != nil {
				t.Fatal(e)
			}

			plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
			if e != nil {
				t.Fatal("compatible tracked topology planning", e)
			}
			result, e := w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil)
			if e != nil || result.Head != plan.Commit {
				t.Fatal("compatible tracked topology apply", result, e)
			}
			got, e := Resolve(ctx, dir, "HEAD", "commit")
			if e != nil || got != plan.Commit {
				t.Fatal(got, e)
			}
			if reverse {
				parents, e := tasks.Git(ctx, dir, "rev-list", "--parents", "-n", "1", "HEAD")
				if e != nil || len(strings.Fields(string(parents))) != 3 {
					t.Fatal("topology fixture did not integrate real divergence", string(parents), e)
				}
				for _, ancestor := range []string{ours, head} {
					if _, e = tasks.Git(ctx, dir, "merge-base", "--is-ancestor", ancestor, "HEAD"); e != nil {
						t.Fatal("divergent topology ancestry lost", e)
					}
				}
				data, e := os.ReadFile(filepath.Join(dir, "a"))
				if e != nil || string(data) != "replacement file\n" {
					t.Fatal(string(data), e)
				}
			} else {
				for _, name := range []string{"b", "c"} {
					data, e := os.ReadFile(filepath.Join(dir, "a", "nested", name))
					if e != nil || string(data) != name+" replacement\n" {
						t.Fatal(string(data), e)
					}
				}
			}
			currentIndex, e := tasks.Git(ctx, dir, "ls-files", "--stage", "-v", "--", "b", "foreign")
			if e != nil || string(currentIndex) != string(originalIndex) {
				t.Fatal("topology adopted foreign/owned index", e)
			}
			for path, want := range map[string]string{"foreign": "foreign unstaged\n", "untracked": "foreign untracked\n", "b": "owned working\n"} {
				data, e := os.ReadFile(filepath.Join(dir, path))
				info, se := os.Stat(filepath.Join(dir, path))
				if e != nil || se != nil || string(data) != want || info.Mode().Perm() != 0600 {
					t.Fatal("lost unrelated bytes/mode", path, e, se)
				}
			}
			message, e := tasks.Git(ctx, dir, "show", "-s", "--format=%an%n%B", head)
			if e != nil || !strings.Contains(string(message), "Foreign Author") || !strings.Contains(string(message), "Co-authored-by: Peer") {
				t.Fatal("foreign authorship/trailer lost", e)
			}
			if _, e = tasks.Git(ctx, dir, "merge-base", "--is-ancestor", base, head); e != nil {
				t.Fatal("original DAG lost", e)
			}
			if e = w.Check(ctx, "publication"); e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestIntegrationTopologyInterruptionAndPhysicalProof(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		reverse bool
		point   string
		damage  bool
		want    string
	}{
		{"no-effect", false, "before-effects", false, "not-applied"},
		{"created-parent", false, "after-directory:a", false, "uncertain"},
		{"removed-parent", true, "after-directory:a/nested", false, "uncertain"},
		{"complete-forward", false, "after-ref", false, "applied"},
		{"complete-reverse", true, "after-ref", false, "applied"},
		{"replaced-parent", false, "after-ref", true, "uncertain"},
		{"mode-parent", false, "after-ref", false, "uncertain"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, dir, base, head := integrationTopologyFixture(t, test.reverse)
			plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
			if e != nil {
				t.Fatal(e)
			}
			hits := 0
			_, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, func(point string) error {
				if point != test.point {
					return nil
				}
				hits++
				return errors.New("lost topology response")
			})
			if e == nil || hits != 1 {
				t.Fatal("fault missed", hits, e)
			}
			if test.damage {
				if e = os.Rename(filepath.Join(dir, "a"), filepath.Join(t.TempDir(), "original")); e != nil {
					t.Fatal(e)
				}
				if e = os.MkdirAll(filepath.Join(dir, "a", "nested"), 0755); e != nil {
					t.Fatal(e)
				}
				for _, name := range []string{"b", "c"} {
					if e = os.WriteFile(filepath.Join(dir, "a", "nested", name), []byte(name+" replacement\n"), 0644); e != nil {
						t.Fatal(e)
					}
				}
			}
			if test.name == "mode-parent" {
				if e = os.Chmod(filepath.Join(dir, "a"), 0700); e != nil {
					t.Fatal(e)
				}
			}
			// Reopen the retained workspace without executing a source or Git effect.
			reopened := *w
			result, e := reopened.ReconcileIntegration(ctx)
			if result.State != test.want || (e != nil) != (test.want == "uncertain") {
				t.Fatal(result, e)
			}
			before, readErr := os.ReadFile(filepath.Join(w.root, "integrations", plan.ID+".json"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			again, againErr := reopened.ReconcileIntegration(ctx)
			if again.State != test.want || (againErr != nil) != (test.want == "uncertain") {
				t.Fatal(again, againErr)
			}
			after, readErr := os.ReadFile(filepath.Join(w.root, "integrations", plan.ID+".json"))
			if readErr != nil || string(before) != string(after) {
				t.Fatal("recovery rewrote original effect proof", readErr)
			}
			if test.want == "uncertain" {
				if _, e = reopened.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e == nil {
					t.Fatal("partial/unproven topology replayed")
				}
			}
			if test.want == "applied" {
				if e = reopened.Check(ctx, "publication"); e != nil {
					t.Fatal(e)
				}
				if got, e := Resolve(ctx, dir, "HEAD", "commit"); e != nil || got != head {
					t.Fatal(got, e)
				}
			}
		})
	}
}

func TestIntegrationTopologyRejectsForeignDirectoryContents(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"untracked", "ignored", "empty-directory", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, dir, base, head := integrationTopologyFixture(t, true)
			path := filepath.Join(dir, "a", "nested", "blocked")
			switch kind {
			case "empty-directory":
				if e := os.Mkdir(path, 0700); e != nil {
					t.Fatal(e)
				}
			case "symlink":
				if e := os.Symlink(t.TempDir(), path); e != nil {
					t.Fatal(e)
				}
			default:
				if e := os.WriteFile(path, []byte("foreign content"), 0600); e != nil {
					t.Fatal(e)
				}
			}
			if kind == "ignored" {
				raw, e := tasks.Git(ctx, dir, "rev-parse", "--git-path", "info/exclude")
				if e != nil {
					t.Fatal(e)
				}
				exclude := strings.TrimSpace(string(raw))
				if !filepath.IsAbs(exclude) {
					exclude = filepath.Join(dir, exclude)
				}
				if e = os.MkdirAll(filepath.Dir(exclude), 0700); e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(exclude, []byte("blocked\n"), 0600); e != nil {
					t.Fatal(e)
				}
			}
			original, e := os.Lstat(path)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = w.PlanIntegration(ctx, integrationSource(head, base)); e == nil {
				t.Fatal("foreign directory endpoint adopted", kind)
			}
			current, e := os.Lstat(path)
			if e != nil || !os.SameFile(original, current) || original.Mode() != current.Mode() {
				t.Fatal("foreign blocker changed", e)
			}
			if got, e := Resolve(ctx, dir, "HEAD", "commit"); e != nil || got != base {
				t.Fatal(got, e)
			}
		})
	}
}

func TestIntegrationTopologyParentFileReplacementBlocksBeforeEffects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base, head := integrationTopologyFixture(t, false)
	plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
	if e != nil {
		t.Fatal(e)
	}
	original := filepath.Join(t.TempDir(), "original-parent")
	path := filepath.Join(dir, "a")
	info, e := os.Stat(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(path, original); e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, []byte("a\n"), info.Mode().Perm()); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(path, info.Mode().Perm()); e != nil {
		t.Fatal(e)
	}
	gates := 0
	_, e = w.ApplyIntegration(ctx, plan.ID, func(context.Context, IntegrationPlan, string) error { gates++; return nil }, nil)
	if e == nil || gates != 0 {
		t.Fatal("same-byte foreign parent replacement admitted", gates, e)
	}
	if got, e := Resolve(ctx, dir, "HEAD", "commit"); e != nil || got != base {
		t.Fatal(got, e)
	}
	// Restoring the original inode restores its original evidence; the foreign
	// replacement remains retained separately instead of being discarded.
	foreign := filepath.Join(t.TempDir(), "foreign-parent")
	if e = os.Rename(path, foreign); e != nil {
		t.Fatal(e)
	}
	if e = os.Rename(original, path); e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	data, e := os.ReadFile(foreign)
	if e != nil || string(data) != "a\n" {
		t.Fatal("foreign replacement discarded", e)
	}
}

func TestIntegrationLegacyParentPlanRetainsIdentityAndRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	head := integrationExternal(t, w, base, "a", "legacy external\n")
	plan, e := w.PlanIntegration(ctx, integrationSource(head, base))
	if e != nil {
		t.Fatal(e)
	}
	// The shipped original v1 format used raw device:inode directory identities.
	// Retain that exact older representation, without inventing mode knowledge.
	for path := range plan.Parents {
		identity, e := storage.DirectoryIdentity(filepath.Join(dir, filepath.FromSlash(path)))
		if e != nil {
			t.Fatal(e)
		}
		plan.Parents[path] = identity
	}
	r, e := w.load()
	if e != nil {
		t.Fatal(e)
	}
	plan, e = w.retainIntegrationPlan(ctx, &r, plan, "prepared")
	if e != nil {
		t.Fatal(e)
	}
	original, e := os.ReadFile(w.integrationPath(plan.ID))
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(original), "Directories") {
		t.Fatal("legacy optional topology field was synthesized")
	}
	if _, e = w.ApplyIntegration(ctx, plan.ID, integrationAllow, func(point string) error {
		if point == "after-ref" {
			return errors.New("lost legacy response")
		}
		return nil
	}); e == nil {
		t.Fatal("fault missed")
	}
	result, e := w.ReconcileIntegration(ctx)
	if e != nil || result.State != "applied" || result.Head != head {
		t.Fatal(result, e)
	}
	if e = w.Check(ctx, "publication"); e != nil {
		t.Fatal(e)
	}
}

func TestIntegrationReplansAfterSourceOwnershipRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	source := integrationSource(integrationExternal(t, w, base, "a", "remote\n"), base)
	before, err := w.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkspace(t, filepath.Join(dir, "b"), "owned\n")
	after, err := inspectWorkspaceWithModes(ctx, dir, &before)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := w.PlanIntegration(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.AcceptOwned(ctx, before, after, []string{"b"}); err != nil {
		t.Fatal(err)
	}
	if _, err = w.ApplyIntegration(ctx, stale.ID, integrationAllow, nil); err == nil {
		t.Fatal("accepted stale ownership")
	}
	if current, err := w.Snapshot(ctx); err != nil || !value.Equal(current, after) {
		t.Fatal("stale plan changed checkout", err)
	}
	plan, err := w.PlanIntegration(ctx, source)
	if err != nil || plan.Previous != stale.ID || plan.ReceiptBefore == stale.ReceiptBefore || len(plan.ForeignPreserved) != 0 {
		t.Fatal("plan did not reflect recovered source edit", err)
	}
	if _, err = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); err != nil {
		t.Fatal(err)
	}
	if err := w.Check(ctx, "editing"); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationRecoveryWithChangedFilesAfterReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	plan, err := w.PlanIntegration(ctx, integrationSource(integrationExternal(t, w, base, "a", "remote\n"), base))
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("interrupt after receipt")
	_, err = w.ApplyIntegration(ctx, plan.ID, integrationAllow, func(phase string) error {
		if phase == "after-ownership" {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "a")
	writeWorkspace(t, path, "unexpected\n")
	if result, err := w.ReconcileIntegration(ctx); err == nil || result.State != "uncertain" {
		t.Fatal("unexpected edit was accepted", result, err)
	}
	writeWorkspace(t, path, "remote\n")
	if result, err := w.ReconcileIntegration(ctx); err != nil || result.State != "applied" {
		t.Fatal(result, err)
	}
}

func TestIntegrationReconcilesRepairModeWithLaterTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	ours := integrationExternal(t, w, base, "a", "ours\n")
	initial, err := w.PlanIntegration(ctx, integrationSource(ours, base))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.ApplyIntegration(ctx, initial.ID, integrationAllow, nil); err != nil {
		t.Fatal(err)
	}
	head := integrationExternal(t, w, base, "a", "theirs\n")
	gitWorkspace(t, w.source, "checkout", "--quiet", "--detach", base)
	gitWorkspace(t, w.source, "update-index", "--chmod=+x", "a")
	gitWorkspace(t, w.source, "-c", "user.name=Original", "-c", "user.email=original@example.invalid", "commit", "--quiet", "-m", "Make executable")
	source := integrationSource(head, gitWorkspace(t, w.source, "rev-parse", "HEAD"))
	plan, err := w.PlanIntegration(ctx, source)
	var conflict *IntegrationConflictError
	if !errors.As(err, &conflict) || plan.ConflictKind != "head" {
		t.Fatal(plan.ConflictKind, err)
	}
	if err := w.ResolveIntegrationConflicts(ctx, plan.ID, []IntegrationResolution{{Path: "a", Content: "resolved\n", Mode: 0640, Evidence: value.Hash([]byte("head repair"))}}); err != nil {
		t.Fatal(err)
	}
	plan, err = w.PlanIntegration(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	state := plan.After.Files["a"]
	if !state.Executable || state.Mode == nil || *state.Mode&0100 == 0 || *state.Mode&0666 != 0640 {
		t.Fatal("later target and retained repair permissions disagree", state, filePermission(state))
	}
	if _, err = w.ApplyIntegration(ctx, plan.ID, integrationAllow, nil); err != nil {
		t.Fatal(err)
	}
	if err = w.Check(ctx, "editing"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "a")); err != nil || string(data) != "resolved\n" {
		t.Fatal("repair content lost", err)
	}
}

func TestIntegrationRejectsSymlinkInIndexOrMergedHead(t *testing.T) {
	t.Parallel()
	for _, layer := range []string{"index", "head"} {
		t.Run(layer, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, dir, base := integrationFixture(t)
			before := snapWorkspace(t, dir)
			path := filepath.Join(dir, "a")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if layer == "index" {
				// Git keeps the staged symlink at a when the regular file is
				// renamed to c. Only the rename endpoint needs a resolution.
				if err := os.Symlink("b", path); err != nil {
					t.Fatal(err)
				}
				gitWorkspace(t, dir, "add", "a")
				gitWorkspace(t, dir, "restore", "--source=HEAD", "--worktree", "a")
				gitWorkspace(t, w.source, "mv", "a", "c")
			} else {
				// A regular working resolution must not hide a symlink at HEAD.
				gitWorkspace(t, w.source, "rm", "a")
				if err := os.Symlink("b", filepath.Join(w.source, "a")); err != nil {
					t.Fatal(err)
				}
				gitWorkspace(t, w.source, "add", "a")
			}
			after := snapWorkspace(t, dir)
			if err := w.AcceptOwned(ctx, before, after, []string{"a"}); err != nil {
				t.Fatal(err)
			}
			gitWorkspace(t, w.source, "-c", "user.name=Original", "-c", "user.email=original@example.invalid", "commit", "--quiet", "-m", "Change path")
			source := integrationSource(gitWorkspace(t, w.source, "rev-parse", "HEAD"), base)
			plan, err := w.PlanIntegration(ctx, source)
			var conflict *IntegrationConflictError
			if !errors.As(err, &conflict) || len(plan.Conflicts) != 1 {
				t.Fatal("expected conflict", plan.Conflicts, err)
			}
			if err = w.ResolveIntegrationConflicts(ctx, plan.ID, []IntegrationResolution{{Path: plan.Conflicts[0].Path, Content: "a\n", Mode: 0644, Evidence: value.Hash([]byte("repair"))}}); err != nil {
				t.Fatal(err)
			}
			if _, err = w.PlanIntegration(ctx, source); err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Fatal("unhandled symlink reached preparation", err)
			}
			if !value.Equal(after, snapWorkspace(t, dir)) {
				t.Fatal("changed checkout during planning")
			}
		})
	}
}
