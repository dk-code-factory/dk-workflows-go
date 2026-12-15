package gitstate

import (
	"context"
	"errors"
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
	ctx := context.Background()
	w, dir, base := integrationFixture(t)
	head := integrationExternal(t, w, base, "a", "external\n")
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(dir, "b"), []byte("owned dirty\n"), 0644); e != nil {
		t.Fatal(e)
	}
	after, e := InspectWorkspace(ctx, dir)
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
	if b, e := tasks.Git(ctx, dir, "show", "HEAD:b"); e != nil || string(b) != "b\n" {
		t.Fatal("dirty bytes were committed", string(b), e)
	}
	if e = w.Check(ctx, "editing"); e != nil {
		t.Fatal(e)
	}
}
func TestIntegrationConflictRetainsOriginalBlobs(t *testing.T) {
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
	for _, point := range []string{"before-effects", "after-file:a", "after-index", "after-ref", "after-ownership"} {
		t.Run(point, func(t *testing.T) {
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
	for _, scenario := range []string{"disjoint", "overlap", "unknown", "proof-loss", "other-task"} {
		t.Run(scenario, func(t *testing.T) {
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
	for _, scenario := range []string{"replaced", "symlink"} {
		t.Run(scenario, func(t *testing.T) {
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
