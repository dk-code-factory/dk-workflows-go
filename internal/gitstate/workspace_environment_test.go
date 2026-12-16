package gitstate

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const workspaceRoutingFixture = "DK_WORKFLOWS_WORKSPACE_ROUTING_FIXTURE"

type routingFixture struct{ Home, Source, Root, ID, Identity, Blocked string }

func TestWorkspaceAmbientGitRoutingCannotChangeSourceIndex(t *testing.T) {
	if path := os.Getenv(workspaceRoutingFixture); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var f routingFixture
		if err = json.Unmarshal(raw, &f); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		loc := storage.Locations{Home: f.Home}
		// Exercise the actual creation path if preparation were to accept the override.
		candidate, err := PrepareWorkspace(ctx, loc, strings.Repeat("b", 32), f.Source, f.Identity)
		if err == nil {
			_, err = candidate.Recover(ctx)
		}
		requireRejected := func(operation string, err error) {
			t.Helper()
			if err == nil || !strings.Contains(err.Error(), "ambient Git routing override "+f.Blocked) {
				t.Fatalf("%s did not reject routing before effects: %v", operation, err)
			}
		}
		requireRejected("create", err)
		_, err = OpenWorkspace(loc, f.ID, f.Source, f.Identity)
		requireRejected("open", err)
		// Already-open capabilities must also guard recovery and later boundaries.
		w := &Workspace{root: f.Root, source: f.Source, id: f.ID, identity: f.Identity}
		_, err = w.Recover(ctx)
		requireRejected("recover", err)
		requireRejected("check", w.Check(ctx, "publication"))
		requireRejected("receipt", w.AcceptOwned(ctx, WorkspaceSnapshot{}, WorkspaceSnapshot{}, nil))
		_, err = InspectWorkspace(ctx, f.Source)
		requireRejected("inspect", err)
		_, err = workspaceGit(ctx, f.Source, "rev-parse", "HEAD")
		requireRejected("native Git", err)
		_, err = workspaceCommit(ctx, f.Source, "HEAD")
		requireRejected("revision", err)
		return
	}
	t.Parallel()
	ctx := context.Background()
	source, git := seriesFixture(t)
	writeWorkspace(t, filepath.Join(source, "source.txt"), "baseline\n")
	git("add", "--", "source.txt")
	git("commit", "--quiet", "-m", "Source baseline")
	loc := storage.Locations{Home: t.TempDir()}
	id := strings.Repeat("a", 32)
	identity := value.Hash([]byte("routing fixture"))
	w, err := PrepareWorkspace(ctx, loc, id, source, identity)
	if err != nil {
		t.Fatal(err)
	}
	info, err := w.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkspace(t, filepath.Join(source, "source.txt"), "foreign staged\n")
	git("add", "--", "source.txt")
	writeWorkspace(t, filepath.Join(source, "source.txt"), "foreign unstaged\n")
	writeWorkspace(t, filepath.Join(source, "untracked"), "foreign untracked\n")
	sourceBefore := snapWorkspace(t, source)
	ownedBefore := snapWorkspace(t, info.Directory)
	index := filepath.Join(source, ".git", "index")
	indexBefore, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	ledgerPath := filepath.Join(w.root, "workspace.json")
	ledgerBefore, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	stagingBefore := git("--no-optional-locks", "diff", "--cached", "--raw", "-z")
	branchesBefore := git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/")
	for _, override := range []struct{ key, value string }{{"GIT_INDEX_FILE", index}, {"GIT_DIR", filepath.Join(source, ".git")}, {"GIT_WORK_TREE", source}, {"GIT_COMMON_DIR", filepath.Join(source, ".git")}, {"GIT_OBJECT_DIRECTORY", filepath.Join(source, ".git", "objects")}, {"GIT_CONFIG_COUNT", "0"}, {"GIT_NAMESPACE", "foreign"}} {
		t.Run(override.key, func(t *testing.T) {
			// Keep serial: cases share one workspace, which the parent recovers after all rejection checks.
			path := filepath.Join(t.TempDir(), "fixture.json")
			if err := storage.Write(path, routingFixture{loc.Home, w.source, w.root, id, identity, override.key}); err != nil {
				t.Fatal(err)
			}
			childCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			child := exec.CommandContext(childCtx, os.Args[0], "-test.run=^TestWorkspaceAmbientGitRoutingCannotChangeSourceIndex$", "-test.timeout=18s")
			child.Env = append(os.Environ(), workspaceRoutingFixture+"="+path, override.key+"="+override.value)
			output, err := child.CombinedOutput()
			if err != nil {
				t.Fatalf("routing subprocess: %v\n%s", err, output)
			}
			current, err := os.ReadFile(index)
			if err != nil || !bytes.Equal(indexBefore, current) {
				t.Fatal("source index bytes changed", err)
			}
			if got := git("--no-optional-locks", "diff", "--cached", "--raw", "-z"); got != stagingBefore {
				t.Fatal("source staging changed")
			}
			if !value.Equal(sourceBefore, snapWorkspace(t, source)) || !value.Equal(ownedBefore, snapWorkspace(t, info.Directory)) {
				t.Fatal("source or worktree content changed")
			}
			if got := git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/"); got != branchesBefore {
				t.Fatal("routing rejection created a branch")
			}
			if current, err := os.ReadFile(ledgerPath); err != nil || !bytes.Equal(current, ledgerBefore) {
				t.Fatal("routing rejection changed ownership history", err)
			}
			root, _ := loc.Path("tasks")
			if _, err := os.Stat(filepath.Join(root, "managed-workspaces", strings.Repeat("b", 32), "workspace.json")); !os.IsNotExist(err) {
				t.Fatal("routing override admitted creation intent", err)
			}
		})
	}
	// Returning to a normal environment preserves the same owned workspace/index.
	reopened, err := OpenWorkspace(loc, id, source, identity)
	if err != nil {
		t.Fatal(err)
	}
	again, err := reopened.Recover(ctx)
	if err != nil || !value.Equal(info, again) {
		t.Fatal(again, err)
	}
	if err = reopened.Check(ctx, "publication"); err != nil {
		t.Fatal(err)
	}
	if !value.Equal(sourceBefore, snapWorkspace(t, source)) || !value.Equal(ownedBefore, snapWorkspace(t, info.Directory)) {
		t.Fatal("normal recovery changed either index")
	}
}
