package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Exercise command startup itself with a real retained task admission and a
// lost receipt after application. No SDK/provider or mutable service is used.
func TestRunWorkspaceReconcilesOriginalPendingSourceEffect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	source := t.TempDir()
	for _, args := range [][]string{{"init", "--quiet"}, {"remote", "add", "origin", "https://github.com/o/r.git"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "Base"}} {
		if _, err := tasks.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := tasks.ID()
	identity := value.Hash([]byte("original request"))
	workspace, err := gitstate.PrepareWorkspace(ctx, loc, id, source, identity)
	if err != nil {
		t.Fatal(err)
	}
	info, err := workspace.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store, err := tasks.NewImplementationStore(loc, "github.com/o/r", "", info.Directory)
	if err != nil {
		t.Fatal(err)
	}
	spec := value.Map{"subject_kind": "repository", "repository": "github.com/o/r", "task": value.Map{"id": id + "/implementation", "instructions": "create exact file"}, "skill": value.Map{"identity": "fixture:implementation", "resources": value.Map{}}, "instructions": value.Map{}, "inputs": value.Map{}, "options": value.Map{}, "cacheable": false, "governing_inputs_complete": true}
	captured, err := tasks.CaptureSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	started, err := store.Start(ctx, captured, tasks.StartOptions{Run: id, Cycle: id})
	if err != nil {
		t.Fatal(err)
	}
	beforeTree, err := tasks.SourceEffectTree(ctx, info.Directory)
	if err != nil {
		t.Fatal(err)
	}
	before, err := gitstate.InspectWorkspace(ctx, info.Directory)
	if err != nil {
		t.Fatal(err)
	}
	hash := value.Hash([]byte("accepted\n"))
	afterTree := value.Merge(beforeTree.Resources, value.Map{"accepted.go": value.Map{"kind": "file", "sha256": hash, "mode": 0644}})
	after := before
	after.Files = map[string]gitstate.FileState{"accepted.go": {Kind: "file", Hash: hash}}
	change := value.Map{"kind": "add", "path": "accepted.go", "after": hash, "after_mode": 0644}
	index := value.Map{"head": before.Head, "ref": before.Ref, "staged": before.Staged, "entries": value.Map{}}
	intent := value.Map{"version": 1, "directory": info.Directory, "before": beforeTree.Resources, "after": afterTree, "index": index, "changes": []any{change}, "routes": value.Map{"accepted.go": "accepted.go"}, "original_resources": value.Map{}, "original_routes": value.Map{}, "action": value.Map{"boundary": "apply", "changes": []any{change}, "evidence": value.Hash([]byte("current inputs"))}, "workspace_before": before, "workspace_after": after}
	if _, err = store.BeginSourceEdit(ctx, captured, value.String(value.Obj(started["claim"])["id"]), intent); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(info.Directory, "accepted.go"), []byte("accepted\n"), 0644); err != nil {
		t.Fatal(err)
	}
	input := value.Map{"id": id, "retained_workflow": true, "managed_workspace": value.Map{"source": source, "identity": identity}}
	if _, _, err = runWorkspace(ctx, loc, input, id, info.Directory, "github.com/o/r", ""); err != nil {
		t.Fatal("startup rejected exact accepted effect", err)
	}
	beforeManifest, _ := store.Read()
	if _, _, err = runWorkspace(ctx, loc, input, id, info.Directory, "github.com/o/r", ""); err != nil {
		t.Fatal(err)
	}
	afterManifest, _ := store.Read()
	if !value.Equal(beforeManifest, afterManifest) {
		t.Fatal("startup replayed or rewrote original receipts")
	}
	rows, err := store.SourceEdits("")
	if err != nil || len(rows) != 1 || value.Obj(rows[0]["observation"])["disposition"] != "applied" {
		t.Fatal(rows, err)
	}
}
