package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestServiceToolContext(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := servicepolicy.Source{Path: filepath.Join(dir, "policy.json")}
	save := func(profile string) {
		t.Helper()
		if err := os.WriteFile(source.Path, []byte(`{"version":1,"repositories":{"o/r":{"profile":"`+profile+`"}}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("observe")
	root := t.TempDir()
	const repo = "github.com/o/r"
	gate, err := source.Admit(repo, root)
	if err != nil {
		t.Fatal(err)
	}
	w := SDKWorker{Provider: agents.Codex, Repository: repo, Directory: root, Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Tools: func(Request) ([]agents.Tool, error) { return RepositoryTools(root, true) }}
	req := Request{ID: "service", Role: "implementation", Invocation: config.Invocation{Instructions: "Update the file", Required: true}, Inputs: value.Map{"permissions": value.Map{"edit_code": true}}}
	prepare := func(g servicepolicy.Gate) agents.Tool {
		t.Helper()
		cfg, _, err := w.Prepare(g.Bind(t.Context()), req)
		if err != nil {
			t.Fatal(err)
		}
		return validationTool(t, cfg.Tools, "write_file")
	}
	call := func(tool agents.Tool) error {
		_, err := tool.Execute(context.Background(), []byte(`{"path":"new.go","expected_sha256":"","content":"new"}`))
		return err
	}
	if err := call(prepare(gate)); err == nil || !strings.Contains(err.Error(), "denies edit_code") {
		t.Fatal(err)
	}
	save("assisted")
	allowed, err := source.Admit(repo, root)
	if err != nil {
		t.Fatal(err)
	}
	write := prepare(allowed)
	save("observe")
	if err := call(write); err == nil || !strings.Contains(err.Error(), "policy changed") {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "new.go")); !os.IsNotExist(err) {
		t.Fatal("unauthorized write", err)
	}
	save("assisted")
	if err := call(write); err != nil {
		t.Fatal(err)
	}
}
