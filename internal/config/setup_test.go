package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func setupFile(t *testing.T, root, path, text string) {
	t.Helper()
	p := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestSetupCleanAndFreshSessionInspectionDoesNotWrite(t *testing.T) {
	t.Parallel()
	l := loader(t)
	root := t.TempDir()
	repo := "github.com/o/r"
	setupFile(t, root, "AGENTS.md", "Run targeted tests. Broad validation belongs in CI.")
	setupFile(t, root, "docs/development.md", "Use Go 1.22 and git.\nRun go test ./pkg -run TestParser.")
	setupFile(t, root, "go.mod", "module fixture\n\ngo 1.22\n")
	first, err := l.InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil || !first.Complete || len(first.Sources) != 2 || first.Validation.BroadLocation != "ci" || len(first.Recipes) == 0 {
		t.Fatal(first, err)
	}
	second, err := (Loader{Locations: l.Locations}).InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil || !value.Equal(first, second) {
		t.Fatal("fresh inspection changed", first, second, err)
	}
	if _, err = os.Stat(l.Locations.Home); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(l.Locations.Home)
	if err != nil || len(entries) != 0 {
		t.Fatal("inspection initialized private state", entries, err)
	}
}
func TestSetupPrivateSourceSelectionAndSelectiveBlockers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := loader(t)
	root := t.TempDir()
	repo := "github.com/o/r"
	setupFile(t, root, "AGENTS.md", "Automation rule")
	setupFile(t, root, "CONTRIBUTING.md", "Human instruction")
	setupFile(t, root, ".gitignore", "AGENTS.md\n")
	policy := value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "human", "include": []any{}, "exclude": []any{"AGENTS.md"}}}
	path, _ := l.admissionPath(repo, "instruction-sources")
	if err := storage.Write(path, policy); err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(path)
	scope, _ := l.ScopePath(repo)
	if err := storage.Write(scope, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "environment": []any{value.Map{"name": "DK_E9_MISSING_ENVIRONMENT_4691", "kind": "environment", "required": true, "skills": []any{"test:integration"}}}, "integrations": []any{value.Map{"name": "future-connector", "kind": "capability", "required": true, "skills": []any{"test:integration"}}}}}}); err != nil {
		t.Fatal(err)
	}
	inventory, err := l.InspectSetup(ctx, root, repo, "", nil)
	if err != nil || inventory.Complete || len(inventory.Sources) != 2 {
		t.Fatal(inventory, err)
	}
	if inventory.Sources[0].Selected || !inventory.Sources[1].Selected {
		t.Fatal("saved source override ignored", inventory.Sources)
	}
	selected, err := inventory.Governing("test:unrelated")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = inventory.Governing("test:integration"); err == nil {
		t.Fatal("required unavailable integration admitted")
	}
	setupFile(t, root, "AGENTS.md", "Excluded changed content")
	fresh, err := l.InspectSetup(ctx, root, repo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	same, err := fresh.Governing("test:unrelated")
	if err != nil || !value.Equal(selected, same) {
		t.Fatal("excluded source invalidated unrelated work", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(original) {
		t.Fatal("inspection migrated source policy")
	}
	policy["policy"] = nil
	if err = storage.Write(path, policy); err != nil {
		t.Fatal(err)
	}
	reset, err := l.InspectSetup(ctx, root, repo, "", nil)
	if err != nil || reset.Policy.Mode != "all" || !reset.Sources[0].Selected {
		t.Fatal("legacy reset marker not preserved", reset, err)
	}
}
func TestSetupPartialInventoryBlocksMalformedAndRefreshFailures(t *testing.T) {
	t.Parallel()
	l := loader(t)
	ctx := context.Background()
	root := t.TempDir()
	repo := "github.com/o/r"
	setupFile(t, root, "CONTRIBUTING.md", "Valid guidance remains inspectable")
	userPath, _ := l.ScopePath("")
	if err := storage.Write(userPath, value.Map{"schema_version": 2}); err != nil {
		t.Fatal(err)
	}
	repoPath, _ := l.ScopePath(repo)
	if err := storage.Write(repoPath, value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "guidance_refresh": value.Map{"status": "failed", "source": "private-rule-index", "error": "refresh unavailable"}}}}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(userPath)
	inventory, err := l.InspectSetup(ctx, root, repo, "", nil)
	if err != nil || inventory.Complete || len(inventory.Sources) != 1 || inventory.Validation != nil || len(inventory.Unresolved) < 2 || inventory.Scopes[1]["status"] != "available" {
		t.Fatal(inventory, err)
	}
	if _, err = inventory.Governing("test:review"); err == nil {
		t.Fatal("failed refresh or malformed settings became defaults")
	}
	after, _ := os.ReadFile(userPath)
	if string(after) != string(before) {
		t.Fatal("inspection rewrote newer scope")
	}
}
func TestSetupUnsafeAndMissingSelectedGuidance(t *testing.T) {
	t.Parallel()
	l := loader(t)
	root := t.TempDir()
	repo := "github.com/o/r"
	outside := t.TempDir()
	setupFile(t, outside, "secret.md", "host text must not be adopted")
	if err := os.Symlink(filepath.Join(outside, "secret.md"), filepath.Join(root, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	policy := value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "custom", "include": []any{"AGENTS.md", "missing.md"}, "exclude": []any{}}}
	a := testAdmission("sources", repo, value.Map{}, policy)
	a.Domain = "instruction-sources"
	if _, err := l.Admit(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	inventory, err := l.InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil || inventory.Complete {
		t.Fatal(inventory, err)
	}
	for _, s := range inventory.Sources {
		if s.Text != "" || s.Status == "inspected" {
			t.Fatal("unsafe or missing source read", s)
		}
	}
	if _, err = inventory.Governing("test:review"); err == nil {
		t.Fatal("unsafe selected source admitted")
	}
}

func TestSetupReplyBoundaryKeepsIntegrationRequirements(t *testing.T) {
	t.Parallel()
	l := loader(t)
	root := t.TempDir()
	repo := "github.com/o/r"
	setupFile(t, root, "AGENTS.md", "Repository rules do not govern feedback reply wording")
	path, _ := l.ScopePath(repo)
	raw := value.Map{"extensions": value.Map{"repository_setup": value.Map{"version": 1, "guidance_refresh": value.Map{"status": "failed", "source": "repo rules", "error": "unavailable"}}}}
	if err := storage.Write(path, raw); err != nil {
		t.Fatal(err)
	}
	inventory, err := l.InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := inventory.Governing("dk-workflows:dk-pr-feedback-reply")
	if err != nil || selected != nil {
		t.Fatal("repository guidance crossed reply boundary", selected, err)
	}
	value.Obj(value.Obj(raw["extensions"])["repository_setup"])["integrations"] = []any{value.Map{"name": "reply-connector", "kind": "capability", "required": true, "skills": []any{"dk-workflows:dk-pr-feedback-reply"}}}
	if err := storage.Write(path, raw); err != nil {
		t.Fatal(err)
	}
	inventory, err = l.InspectSetup(context.Background(), root, repo, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = inventory.Governing("dk-workflows:dk-pr-feedback-reply"); err == nil {
		t.Fatal("reply bypassed required unavailable integration")
	}
}
