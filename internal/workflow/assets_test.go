package workflow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	agents "github.com/dkropachev/universal-ai-sdk"
)

func TestAssignmentNativeFilesKeepDistinctConsumedBehavior(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "native")
	// This tests assignment files against a fixture, not native setup (whose
	// pinned provider binaries currently support Linux only).
	if err := storage.Atomic(filepath.Join(dir, ".universal-runtime"), []byte("universal-ai-sdk-native-v2\n")); err != nil {
		t.Fatal(err)
	}
	l := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	request := Request{Invocation: config.Invocation{Skill: "dk-workflows:dk-code-simplify", Options: value.Map{}, Behavior: value.Map{"default": value.Map{"override": "first selected responsibility"}}}}
	_, first, err := InstallAssignment(context.Background(), dir, agents.Codex, request, l, "", "")
	if err != nil {
		t.Fatal(err)
	}
	request.Invocation.Behavior = value.Map{"default": value.Map{"override": "second selected responsibility"}}
	_, second, err := InstallAssignment(context.Background(), dir, agents.Codex, request, l, "", "")
	if err != nil || first == second {
		t.Fatal(first, second, err)
	}
	for name, want := range map[string]string{first: "first selected responsibility", second: "second selected responsibility"} {
		b, err := os.ReadFile(filepath.Join(dir, "state", "codex", "skills", name, "SKILL.md"))
		if err != nil || !strings.Contains(string(b), want) {
			t.Fatal(name, err)
		}
	}
	reader, err := AssignmentReader(dir, first)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state", "codex", "skills", first, "SKILL.md")
	if err = os.WriteFile(path, []byte("changed assignment"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = reader.Execute(context.Background(), nil); err == nil {
		t.Fatal("changed selected assignment accepted")
	}
	if _, err = AssignmentReader(dir, "go-dk-../../auth.json"); err == nil {
		t.Fatal("private runtime path escaped")
	}
}
