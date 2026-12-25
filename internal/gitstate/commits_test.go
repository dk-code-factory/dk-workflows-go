package gitstate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func commitAllow(context.Context, CommitPlan, string) error { return nil }
func commitRules() CommitRules {
	return CommitRules{MaxMessageLine: 80, RequiredTrailers: []string{}, Grouping: "semantic"}
}
func commitScope(base string) CommitScope {
	return CommitScope{Task: "request/commit-preparation", Base: base, Governing: value.Hash([]byte("rules")), Rules: commitRules()}
}
func TestCommitPreparationOwnedKindsAndForeignIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	// Admit a real foreign staged/unstaged/untracked baseline through the existing
	// integration overlay, which records preserved foreign paths explicitly.
	writeWorkspace(t, filepath.Join(info.Directory, "foreign"), "foreign staged\n")
	gitWorkspace(t, info.Directory, "add", "foreign")
	writeWorkspace(t, filepath.Join(info.Directory, "foreign"), "foreign working\n")
	writeWorkspace(t, filepath.Join(info.Directory, "untracked"), "untracked\n")
	external := integrationExternal(t, w, info.Base, "external", "external\n")
	integration, e := w.PlanIntegration(ctx, integrationSource(external, info.Base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, integration.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	writeWorkspace(t, filepath.Join(info.Directory, "created"), "created\n")
	writeWorkspace(t, filepath.Join(info.Directory, "source.txt"), "modified\n")
	if e = os.Remove(filepath.Join(info.Directory, ".gitignore")); e != nil {
		t.Fatal(e)
	}
	after, e := inspectWorkspaceWithModes(ctx, info.Directory, &before)
	if e != nil {
		t.Fatal(e)
	}
	paths := []string{".gitignore", "created", "source.txt"}
	if e = w.AcceptOwned(ctx, before, after, paths); e != nil {
		t.Fatal(e)
	}
	groups := []CommitGroup{{Paths: []string{"created"}, Message: "Create accepted file\n"}, {Paths: []string{".gitignore", "source.txt"}, Message: "Modify and delete accepted files\n"}}
	p, e := w.PlanCommits(ctx, commitScope(info.Base), groups, commitAllow)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
		t.Fatal(e)
	}
	if got := gitWorkspace(t, info.Directory, "show", "HEAD:created"); got != "created" {
		t.Fatal(got)
	}
	if got := gitWorkspace(t, info.Directory, "diff", "--cached", "--name-only"); got != "foreign" {
		t.Fatal("foreign index lost", got)
	}
	raw, e := os.ReadFile(filepath.Join(info.Directory, "foreign"))
	if e != nil || string(raw) != "foreign working\n" {
		t.Fatal(string(raw), e)
	}
	if got := gitWorkspace(t, info.Directory, "ls-tree", "-r", "--name-only", "HEAD"); strings.Contains(got, "foreign") || strings.Contains(got, "untracked") || strings.Contains(got, ".gitignore") {
		t.Fatal("foreign or deleted included", got)
	}
	if e = w.Check(ctx, "staging"); e != nil {
		t.Fatal(e)
	}
	_, paths, e = w.CommitChanges(ctx)
	if e != nil || len(paths) != 0 {
		t.Fatal(paths, e)
	}
}
func TestCommitPreparationInterruptionWindows(t *testing.T) {
	t.Parallel()
	for _, window := range []string{"before-ref", "after-ref", "after-index", "after-receipt"} {
		t.Run(window, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, _ := workspaceFixture(t)
			before, e := w.Snapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			writeWorkspace(t, filepath.Join(info.Directory, "source.txt"), "changed\n")
			after := snapWorkspace(t, info.Directory)
			if e = w.AcceptOwned(ctx, before, after, []string{"source.txt"}); e != nil {
				t.Fatal(e)
			}
			p, e := w.PlanCommits(ctx, commitScope(info.Base), []CommitGroup{{Paths: []string{"source.txt"}, Message: "Commit once\n"}}, commitAllow)
			if e != nil {
				t.Fatal(e)
			}
			_, e = w.ApplyCommits(ctx, p.ID, commitAllow, func(phase string) error {
				if phase == window {
					return errors.New("crash")
				}
				return nil
			})
			if e == nil {
				t.Fatal("missing interruption")
			}
			_, state, e := w.ReconcileCommits(ctx)
			expected := "applied"
			if window == "before-ref" {
				expected = "not-applied"
			}
			if window == "after-ref" {
				expected = "uncertain"
			}
			if state != expected {
				t.Fatal(state, e)
			}
			if state == "uncertain" {
				if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e == nil {
					t.Fatal("replayed mixed effect")
				}
				return
			}
			if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
				t.Fatal(e)
			}
			for i := 0; i < 2; i++ {
				_, state, e = w.ReconcileCommits(ctx)
				if e != nil || state != "applied" {
					t.Fatal(state, e)
				}
			}
			if got := gitWorkspace(t, info.Directory, "rev-list", "--count", info.Base+"..HEAD"); got != "1" {
				t.Fatal("duplicate commits", got)
			}
		})
	}
}

func TestCommitRewriteSplitsAndGroupsWholeSeriesWithOriginalAuthors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	first := integrationExternal(t, w, info.Base, "large", "one\ntwo\n")
	// A second author is a separate inherited original, even if every final byte
	// could mechanically be placed in one commit.
	second := integrationExternal(t, w, first, "peer", "peer\n")
	sourceTree, e := Resolve(ctx, w.source, second, "tree")
	if e != nil {
		t.Fatal(e)
	}
	captured, e := Series(ctx, w.source, first, second)
	if e != nil {
		t.Fatal(e)
	}
	author := value.Obj(value.Clone(value.Obj(value.List(captured["commits"])[0])["author"]))
	author["name"] = "Other Author"
	author["email"] = "other@example.invalid"
	second, e = tasks.ControllerCommitTree(ctx, w.source, sourceTree, first, "External change\n\nCo-authored-by: Peer <peer@example.invalid>\n", author)
	if e != nil {
		t.Fatal(e)
	}

	ip, e := w.PlanIntegration(ctx, integrationSource(second, info.Base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, ip.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	original, e := Series(ctx, info.Directory, info.Base, second)
	if e != nil {
		t.Fatal(e)
	}
	a := value.Obj(value.List(original["commits"])[0])
	b := value.Obj(value.List(original["commits"])[1])
	trailer := "\n\nCo-authored-by: Peer <peer@example.invalid>\n"
	groups := []RewriteGroup{{Sources: []string{first}, Changes: []RewriteChange{{Path: "large", Content: "one\n", Mode: 0644}}, Message: "Split first line" + trailer}, {Sources: []string{first}, Changes: []RewriteChange{{Path: "large", Content: "one\ntwo\n", Mode: 0644}}, Message: "Split second line" + trailer}, {Sources: []string{second}, Changes: []RewriteChange{{Path: "peer", Content: "peer\n", Mode: 0644}}, Message: "Preserve peer contribution" + trailer}}
	scope := commitScope(info.Base)
	scope.Rules.MaxAddedLines = 1
	if _, e = w.PlanRewrite(ctx, scope, groups, "", commitAllow); e == nil {
		t.Fatal("generic commit permission authorized rewrite")
	}
	p, e := w.PlanRewrite(ctx, scope, groups, value.Hash([]byte("original explicit scoped human answer")), commitAllow)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
		t.Fatal(e)
	}
	candidate, e := Series(ctx, info.Directory, info.Base, p.After.Head)
	if e != nil {
		t.Fatal(e)
	}
	if e = VerifyMappedRewrite(original, candidate, p.Mapping); e != nil {
		t.Fatal(e)
	}
	if len(value.List(candidate["commits"])) != 3 || candidate["tree"] != original["tree"] {
		t.Fatal(candidate)
	}
	for i, c := range value.List(candidate["commits"]) {
		expected := a["author"]
		if i == 2 {
			expected = b["author"]
		}
		if !value.Equal(value.Obj(c)["author"], expected) {
			t.Fatal("author mapping lost")
		}
	}
	if _, e = w.Recover(ctx); e != nil {
		t.Fatal("reopen after rewrite", e)
	}
	// Repeated recovery retains physical commit identities.
	for i := 0; i < 2; i++ {
		p2, state, e := w.ReconcileCommits(ctx)
		if e != nil || state != "applied" || p2.After.Head != p.After.Head {
			t.Fatal(state, e)
		}
	}
}
func TestCommitPolicyRejectsInheritedMessagesAndConfiguredLimits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, git := seriesFixture(t)
	base := git("rev-parse", "HEAD")
	writeWorkspace(t, filepath.Join(dir, "large"), "one\ntwo\n")
	git("add", "large")
	git("commit", "-m", "Missing trailer")
	p := commitRules()
	p.RequiredTrailers = []string{"Signed-off-by"}
	if _, e := ValidateCommitSeries(ctx, dir, base, "HEAD", p); e == nil {
		t.Fatal("inherited message not assessed")
	}
	p.RequiredTrailers = []string{}
	p.MaxAddedLines = 1
	if _, e := ValidateCommitSeries(ctx, dir, base, "HEAD", p); e == nil {
		t.Fatal("inherited size not assessed")
	}
	p.MaxAddedLines = 0
	p.MaxFiles = 1
	if _, e := ValidateCommitSeries(ctx, dir, base, "HEAD", p); e != nil {
		t.Fatal(e)
	}
}

func TestCommitPreparationRejectsChangedOriginalsAndGates(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"working", "index", "mode", "parent", "head", "gate", "unknown-record"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, _ := workspaceFixture(t)
			before, e := w.Snapshot(ctx)
			if e != nil {
				t.Fatal(e)
			}
			writeWorkspace(t, filepath.Join(info.Directory, "owned/file"), "accepted\n")
			after := snapWorkspace(t, info.Directory)
			if e = w.AcceptOwned(ctx, before, after, []string{"owned/file"}); e != nil {
				t.Fatal(e)
			}
			p, e := w.PlanCommits(ctx, commitScope(info.Base), []CommitGroup{{Paths: []string{"owned/file"}, Message: "Accepted\n"}}, commitAllow)
			if e != nil {
				t.Fatal(e)
			}
			gate := CommitGate(commitAllow)
			switch change {
			case "working":
				writeWorkspace(t, filepath.Join(info.Directory, "owned/file"), "foreign race\n")
			case "index":
				gitWorkspace(t, info.Directory, "add", "owned/file")
			case "mode":
				if e = os.Chmod(filepath.Join(info.Directory, "owned/file"), 0755); e != nil {
					t.Fatal(e)
				}
			case "parent":
				if e = os.Rename(filepath.Join(info.Directory, "owned"), filepath.Join(info.Directory, "old-owned")); e != nil {
					t.Fatal(e)
				}
				if e = os.Mkdir(filepath.Join(info.Directory, "owned"), 0700); e != nil {
					t.Fatal(e)
				}
				writeWorkspace(t, filepath.Join(info.Directory, "owned/file"), "accepted\n")
			case "head":
				gitWorkspace(t, info.Directory, "-c", "user.name=Foreign", "-c", "user.email=foreign@example.invalid", "commit", "--allow-empty", "-m", "Foreign commit")
			case "gate":
				gate = func(context.Context, CommitPlan, string) error { return errors.New("current permission denied") }
			case "unknown-record":
				raw, e := os.ReadFile(w.commitPath(p.ID))
				if e != nil {
					t.Fatal(e)
				}
				raw = []byte(strings.Replace(string(raw), `"version":1`, `"version":99`, 1))
				if e = os.WriteFile(w.commitPath(p.ID), raw, 0600); e != nil {
					t.Fatal(e)
				}
			}
			head := gitWorkspace(t, info.Directory, "rev-parse", "HEAD")
			if _, e = w.ApplyCommits(ctx, p.ID, gate, nil); e == nil {
				t.Fatal("changed original or gate admitted")
			}
			if got := gitWorkspace(t, info.Directory, "rev-parse", "HEAD"); got != head {
				t.Fatal("rejection changed live history")
			}
		})
	}
}

func TestCommitRewriteIncludesAcceptedDirtyTreeAndPreservesForeignIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	writeWorkspace(t, filepath.Join(info.Directory, "foreign"), "foreign staged\n")
	if e := os.Chmod(filepath.Join(info.Directory, "foreign"), 0755); e != nil {
		t.Fatal(e)
	}
	gitWorkspace(t, info.Directory, "add", "foreign")
	gitWorkspace(t, info.Directory, "update-index", "--assume-unchanged", "foreign")
	writeWorkspace(t, filepath.Join(info.Directory, "foreign"), "foreign working\n")
	writeWorkspace(t, filepath.Join(info.Directory, "untracked"), "untracked\n")
	writeWorkspace(t, filepath.Join(info.Directory, "ignored"), "ignored\n")
	external := integrationExternal(t, w, info.Base, "external", "external\n")
	ip, e := w.PlanIntegration(ctx, integrationSource(external, info.Base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, ip.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	foreignIndex := gitWorkspace(t, info.Directory, "ls-files", "--stage", "-v", "--", "foreign")
	before, e := w.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	writeWorkspace(t, filepath.Join(info.Directory, "new"), "one\ntwo\n")
	after, e := inspectWorkspaceWithModes(ctx, info.Directory, &before)
	if e != nil {
		t.Fatal(e)
	}
	if e = w.AcceptOwned(ctx, before, after, []string{"new"}); e != nil {
		t.Fatal(e)
	}
	scope := commitScope(info.Base)
	scope.Rules.MaxAddedLines = 1
	groups := []RewriteGroup{{Sources: []string{"accepted-owned"}, Changes: []RewriteChange{{Path: "new", Content: "one\n", Mode: 0644}}, Message: "First accepted hunk\n"}, {Sources: []string{"accepted-owned"}, Changes: []RewriteChange{{Path: "new", Content: "one\ntwo\n", Mode: 0644}}, Message: "Second accepted hunk\n"}}
	groups = append([]RewriteGroup{{Sources: []string{external}, Changes: []RewriteChange{{Path: "external", Content: "external\n", Mode: 0644}}, Message: "Retain original external\n\nCo-authored-by: Peer <peer@example.invalid>\n"}}, groups...)
	p, e := w.PlanRewrite(ctx, scope, groups, value.Hash([]byte("scoped rewrite permission")), commitAllow)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
		t.Fatal(e)
	}
	if e = w.Check(ctx, "staging"); e != nil {
		t.Fatal(e)
	}
	if got := gitWorkspace(t, info.Directory, "show", "HEAD:new"); got != "one\ntwo" {
		t.Fatal(got)
	}
	if got := gitWorkspace(t, info.Directory, "diff", "--cached", "--name-only"); got != "foreign" {
		t.Fatal("foreign staging lost or owned index not updated", got)
	}
	if got := gitWorkspace(t, info.Directory, "ls-files", "--stage", "-v", "--", "foreign"); got != foreignIndex {
		t.Fatal("foreign index flags/blob/mode changed", got, foreignIndex)
	}
	for path, content := range map[string]string{"foreign": "foreign working\n", "untracked": "untracked\n", "ignored": "ignored\n"} {
		raw, err := os.ReadFile(filepath.Join(info.Directory, path))
		if err != nil || string(raw) != content {
			t.Fatal(path, string(raw), err)
		}
	}
	if physical, e := os.Stat(filepath.Join(info.Directory, "foreign")); e != nil || physical.Mode().Perm() != 0755 {
		t.Fatal("foreign working mode changed", physical, e)
	}
	if got := gitWorkspace(t, info.Directory, "ls-tree", "-r", "--name-only", "HEAD"); strings.Contains(got, "foreign") || strings.Contains(got, "untracked") || strings.Contains(got, "ignored\n") {
		t.Fatal("foreign content committed", got)
	}
	if len(p.Commits) != 3 || p.Before.Head != external || p.OriginalHead == info.Base {
		t.Fatal("source mapping lost accepted uncommitted tree", p)
	}
}

func TestCommitRewriteGroupsMatchingSourcesAndRetainsTrailerInterpretation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info, _ := workspaceFixture(t)
	first := integrationExternal(t, w, info.Base, "one", "one\n")
	second := integrationExternal(t, w, first, "two", "two\n")
	captured, e := Series(ctx, w.source, info.Base, second)
	if e != nil {
		t.Fatal(e)
	}
	author := value.Obj(value.Obj(value.List(captured["commits"])[0])["author"])
	tree, e := Resolve(ctx, w.source, second, "tree")
	if e != nil {
		t.Fatal(e)
	}
	second, e = tasks.ControllerCommitTree(ctx, w.source, tree, first, "Second\n\nCo-authored-by: Peer <peer@example.invalid>\n", author)
	if e != nil {
		t.Fatal(e)
	}
	ip, e := w.PlanIntegration(ctx, integrationSource(second, info.Base))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.ApplyIntegration(ctx, ip.ID, integrationAllow, nil); e != nil {
		t.Fatal(e)
	}
	groups := []RewriteGroup{{Sources: []string{first, second}, Changes: []RewriteChange{{Path: "one", Content: "one\n", Mode: 0644}, {Path: "two", Content: "two\n", Mode: 0644}}, Message: "Group matching original author\n\nCo-authored-by: Peer <peer@example.invalid>\n"}}
	scope := commitScope(info.Base)
	scope.Rules.Grouping = "single"
	p, e := w.PlanRewrite(ctx, scope, groups, value.Hash([]byte("explicit group authorization")), commitAllow)
	if e != nil {
		t.Fatal(e)
	}
	// Changing native trailer interpretation must not downgrade original metadata
	// into an apparently empty trailer set after a valid preparation.
	gitWorkspace(t, info.Directory, "config", "trailer.separators", "=")
	if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e == nil {
		t.Fatal("changed original trailer interpretation accepted")
	}
	gitWorkspace(t, info.Directory, "config", "--unset", "trailer.separators")
	if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
		t.Fatal(e)
	}
	if got := gitWorkspace(t, info.Directory, "rev-list", "--count", info.Base+"..HEAD"); got != "1" {
		t.Fatal("configured grouping not applied", got)
	}
}
func TestCommitRewriteReconcilesRefAndReceiptWindows(t *testing.T) {
	t.Parallel()
	for _, window := range []string{"before-ref", "after-ref", "after-index", "after-receipt"} {
		t.Run(window, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w, info, _ := workspaceFixture(t)
			original := integrationExternal(t, w, info.Base, "one", "one\n")
			ip, e := w.PlanIntegration(ctx, integrationSource(original, info.Base))
			if e != nil {
				t.Fatal(e)
			}
			if _, e = w.ApplyIntegration(ctx, ip.ID, integrationAllow, nil); e != nil {
				t.Fatal(e)
			}
			p, e := w.PlanRewrite(ctx, commitScope(info.Base), []RewriteGroup{{Sources: []string{original}, Changes: []RewriteChange{{Path: "one", Content: "one\n", Mode: 0644}}, Message: "Reword original once\n\nCo-authored-by: Peer <peer@example.invalid>\n"}}, value.Hash([]byte("exact rewrite permission")), commitAllow)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, func(phase string) error {
				if phase == window {
					return errors.New("interrupted")
				}
				return nil
			}); e == nil {
				t.Fatal("fault missing")
			}
			_, state, e := w.ReconcileCommits(ctx)
			expected := "applied"
			if window == "before-ref" {
				expected = "not-applied"
			}
			if e != nil || state != expected {
				t.Fatal(state, e)
			}
			if _, e = w.ApplyCommits(ctx, p.ID, commitAllow, nil); e != nil {
				t.Fatal(e)
			}
			for i := 0; i < 2; i++ {
				reopened, e := w.Recover(ctx)
				if e != nil || reopened.Base != p.After.Head {
					t.Fatal(reopened, e)
				}
			}
			if got := gitWorkspace(t, info.Directory, "rev-list", "--count", info.Base+"..HEAD"); got != "1" {
				t.Fatal("duplicate rewrite commits", got)
			}
		})
	}
}

func TestCommitSubjectCannotSatisfyRequiredTrailer(t *testing.T) {
	t.Parallel()
	rules := commitRules()
	rules.RequiredTrailers = []string{"Fix"}
	if err := rules.Message("Fix: handle empty input\n"); err == nil {
		t.Fatal("subject supplied required trailer")
	}
	if err := rules.Message("Subject\n\nFix: handle empty input\n"); err != nil {
		t.Fatal(err)
	}
}

func TestCommitRewriteUsesNativeTrailerSeparatorsAndKeepsPriorPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, info := acceptedRewritePlanningFixture(t)
	gitWorkspace(t, info.Directory, "config", "trailer.separators", "=")
	groups := planningRewriteGroups()
	groups[0].Message += "\nNote: first paragraph\n"
	groups[1].Message += "\nNote: second paragraph\n"
	scope := commitScope(info.Base)
	permit := value.Hash([]byte("rewrite permission"))
	first, err := w.PlanRewrite(ctx, scope, groups, permit, commitAllow)
	if err != nil {
		t.Fatal("ordinary paragraphs were interpreted as trailers", err)
	}
	scope.Task = "another/commit-preparation"
	if _, err := w.PlanRewrite(ctx, scope, groups, permit, commitAllow); err == nil || !strings.Contains(err.Error(), "prior commit") {
		t.Fatal("replaced pending rewrite", err)
	}
	if p, state, err := w.ReconcileCommits(ctx); err != nil || state != "prepared" || p.ID != first.ID {
		t.Fatal("lost original plan", state, err)
	}
}

func TestCommitOwnershipReadErrorIsNotAnEmptyPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, _ := acceptedRewritePlanningFixture(t)
	r := mustWorkspaceRecord(t, w)
	if err := os.Remove(filepath.Join(w.root, "receipts", r.Receipt+".json")); err != nil {
		t.Fatal(err)
	}
	if paths, err := w.commitOwnedPaths(ctx, r, *r.Expected); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("lost receipt was ignored", paths, err)
	}
}

func TestCommitRetentionPreservesExistingIndexProof(t *testing.T) {
	t.Parallel()
	w := &Workspace{root: t.TempDir()}
	data := []byte("retained index")
	hash, err := w.retainCommitIndex(data)
	if err != nil {
		t.Fatal(err)
	}
	path := w.commitIndexPath(hash)
	original := time.Unix(1000000000, 0)
	if err = os.Chtimes(path, original, original); err != nil {
		t.Fatal(err)
	}
	if again, err := w.retainCommitIndex(data); err != nil || again != hash {
		t.Fatal("failed to reuse identical proof", err)
	}
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(original) {
		t.Fatal("rewrote an identical proof", err)
	}
	if err = os.WriteFile(path, []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = w.retainCommitIndex(data); err == nil {
		t.Fatal("damaged proof was overwritten")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "damaged" {
		t.Fatal("retained evidence changed", err)
	}
}
