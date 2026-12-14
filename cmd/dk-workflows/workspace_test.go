package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRunUsesRetainedWorkspaceAndRejectsSourceDirectory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loc := storage.Locations{Home: t.TempDir()}
	source := t.TempDir()
	for _, args := range [][]string{{"init", "--quiet"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "Base"}} {
		if _, err := tasks.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := strings.Repeat("e", 32)
	identity := value.Hash([]byte("accepted request"))
	if _, err := tasks.CreateWorkflow(ctx, loc, id, source); err != nil {
		t.Fatal(err)
	}
	w, err := gitstate.PrepareWorkspace(ctx, loc, id, source, identity)
	if err != nil {
		t.Fatal(err)
	}
	info, err := w.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	request := value.Map{"id": id, "invocation": value.Map{"skill": "dk-workflows:dk-config"}, "inputs": value.Map{"action": "inspect"}, "retained_workflow": true, "managed_workspace": value.Map{"source": source, "identity": identity}}
	input := filepath.Join(t.TempDir(), "request.json")
	if err = storage.Write(input, request); err != nil {
		t.Fatal(err)
	}
	run := func(directory string) error {
		var out, diag bytes.Buffer
		return command(ctx, []string{"run", "--input", input, "--runtime", filepath.Join(t.TempDir(), "uninstalled"), "--repository", "github.com/o/r", "--directory", directory, "--run", id}, &out, &diag, loc)
	}
	if err = run(source); err == nil || !strings.Contains(err.Error(), "runtime directory") {
		t.Fatal("wrong runtime checkout accepted", err)
	}
	if err = run(info.Directory); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(info.Directory, "foreign"), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = run(info.Directory); err == nil || !strings.Contains(err.Error(), "foreign") {
		t.Fatal("CLI recovery accepted foreign content", err)
	}
}
