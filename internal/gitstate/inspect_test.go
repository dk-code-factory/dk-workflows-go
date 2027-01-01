package gitstate

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func inspectionFixture(t *testing.T) (string, func(...string) string, func(string, string)) {
	t.Helper()
	dir := t.TempDir()
	g, err := inspection(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := g.run(args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(out)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.com")
	git("config", "commit.gpgsign", "false")
	return dir, git, write
}

func TestInspectChanges(t *testing.T) {
	t.Parallel()
	dir, git, write := inspectionFixture(t)
	write("file", "staged\n")
	git("add", "file")
	before, err := InspectChanges(t.Context(), dir)
	if err != nil || before["head"] != nil || !strings.Contains(value.String(before["staged_patch"]), "+staged") {
		t.Fatal(before, err)
	}
	git("commit", "-qm", "initial")
	write("file", "second\n")
	git("add", "file")
	write("file", "unstaged\n")
	write("untracked\nname", "private")
	write(".gitattributes", "file filter=fixture\n")
	git("config", "filter.fixture.clean", "touch marker; cat")
	git("config", "filter.fixture.required", "true")
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	index := read(".git/index")
	result, err := InspectChanges(t.Context(), dir)
	if err != nil || result["head"] != git("rev-parse", "HEAD") || !strings.Contains(value.String(result["staged_patch"]), "+second") || !strings.Contains(value.String(result["unstaged_patch"]), "+unstaged") || !slices.Contains(value.List(value.Clone(result["disabled_filter_drivers"])), any("fixture")) || !value.Equal(result["untracked_paths"], []string{".gitattributes", "untracked\nname"}) {
		t.Fatal(result, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker")); !os.IsNotExist(err) || !bytes.Equal(index, read(".git/index")) || string(read("file")) != "unstaged\n" {
		t.Fatal("inspection changed checkout or executed filter", err)
	}
}

func TestInspectSeries(t *testing.T) {
	t.Parallel()
	dir, git, write := inspectionFixture(t)
	write("a", "base")
	git("add", ".")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	git("switch", "-qc", "feature")
	write("a", "first")
	git("commit", "-qam", "first")
	write("b", "new")
	git("add", "b")
	git("commit", "-qm", "second")
	head := git("rev-parse", "HEAD")
	git("switch", "-q", "main")
	write("unrelated", "unrelated")
	git("add", ".")
	git("commit", "-qm", "other")
	git("replace", head, base)
	result, err := InspectSeries(t.Context(), dir, "main", "feature")
	if err != nil || result["merge_base"] != base || result["head"] != head || len(value.List(result["commits"])) != 2 {
		t.Fatal(result, err)
	}
	last := value.Obj(value.List(result["commits"])[1])
	if last["message"] != "second\n" || value.Obj(last["committer"])["name"] != "Fixture" || !value.Equal(last["changed_paths"], []string{"b"}) {
		t.Fatal(last)
	}
	empty, err := InspectSeries(t.Context(), dir, "main", "main")
	if err != nil || len(value.List(empty["commits"])) != 0 {
		t.Fatal(empty, err)
	}
	if _, err := InspectSeries(t.Context(), dir, "main", "--all"); err == nil {
		t.Fatal("accepted invalid head")
	}
}

func TestInspectChangesIgnoresRouting(t *testing.T) {
	t.Parallel()
	if dir := os.Getenv("DK_INSPECT_FIXTURE"); dir != "" {
		result, err := InspectChanges(t.Context(), dir)
		if err != nil || !strings.Contains(value.String(result["staged_patch"]), "+intended") {
			t.Fatal(result, err)
		}
		return
	}
	dir, git, write := inspectionFixture(t)
	write("file", "intended\n")
	git("add", "file")
	other, _, _ := inspectionFixture(t)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInspectChangesIgnoresRouting$")
	cmd.Env = append(os.Environ(), "DK_INSPECT_FIXTURE="+dir, "GIT_DIR="+filepath.Join(other, ".git"), "GIT_INDEX_FILE="+filepath.Join(other, ".git", "index"), "GIT_WORK_TREE="+other)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func TestInspectChangesRejectsUnmerged(t *testing.T) {
	t.Parallel()
	dir, git, write := inspectionFixture(t)
	write("a", "base\n")
	git("add", ".")
	git("commit", "-qm", "base")
	git("switch", "-qc", "topic")
	write("a", "topic\n")
	git("commit", "-qam", "topic")
	git("switch", "-q", "main")
	write("a", "other\n")
	git("commit", "-qam", "other")
	g, err := inspection(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.run("merge", "topic"); err == nil {
		t.Fatal("expected conflict")
	}
	if _, err := InspectChanges(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatal(err)
	}
}

func TestInspectChangesSubmodule(t *testing.T) {
	t.Parallel()
	dir, git, write := inspectionFixture(t)
	git("init", "-q", "-b", "main", "child")
	child := func(args ...string) string { return git(append([]string{"-C", "child"}, args...)...) }
	write("child/file", "first\n")
	write("child/.gitattributes", "file filter=childOnly\n")
	child("add", ".")
	child("-c", "user.name=Fixture", "-c", "user.email=test@example.com", "commit", "--no-gpg-sign", "-qm", "child")
	git("update-index", "--add", "--cacheinfo", "160000,"+child("rev-parse", "HEAD")+",child")
	git("commit", "-qm", "base")
	git("config", "diff.submodule", "diff")
	child("config", "filter.childOnly.clean", "touch marker; cat")
	child("config", "filter.childOnly.required", "true")
	write("child/file", "dirty content\n")
	nested := filepath.Join(dir, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	result, err := InspectChanges(t.Context(), nested)
	if err != nil || result["checkout"] != physical || !slices.Contains(value.List(value.Clone(result["disabled_filter_drivers"])), any("childOnly")) || !strings.Contains(value.String(result["unstaged_patch"]), "-dirty") {
		t.Fatal(result, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "child", "marker")); !os.IsNotExist(err) {
		t.Fatal("child filter ran", err)
	}
}

func TestInspectSeriesMergeHistory(t *testing.T) {
	t.Parallel()
	dir, git, write := inspectionFixture(t)
	commit := func(path string) string {
		write(path, path)
		git("add", path)
		git("commit", "-qm", path)
		return git("rev-parse", "HEAD")
	}
	base := commit("base")
	git("switch", "-qc", "side")
	side := commit("side")
	git("switch", "-q", "main")
	main := commit("main")
	git("merge", "-q", "--no-ff", "-m", "merge", "side")
	result, err := InspectSeries(t.Context(), dir, base, "HEAD")
	commits := value.List(result["commits"])
	if err != nil || len(commits) != 3 || result["reviewed_tree"] != git("rev-parse", "HEAD^{tree}") {
		t.Fatal(result, err)
	}
	merge := value.Obj(commits[2])
	if !value.Equal(merge["parents"], []string{main, side}) || !value.Equal(merge["changed_paths"], []string{"main", "side"}) {
		t.Fatal(merge)
	}
	series, err := Series(t.Context(), dir, base, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if err = AttachCleanupPatches(t.Context(), dir, series); err != nil {
		t.Fatal(err)
	}
	patches := value.List(value.Obj(value.List(series["commits"])[2])["parent_patches"])
	if len(patches) != 2 || value.Obj(patches[0])["parent"] != main || !strings.Contains(value.String(value.Obj(patches[0])["patch"]), "+side") || value.Obj(patches[1])["parent"] != side || !strings.Contains(value.String(value.Obj(patches[1])["patch"]), "+main") || !strings.Contains(value.String(series["final_patch"]), "+main") {
		t.Fatal(series)
	}
	git("switch", "--orphan", "other")
	unrelated := commit("other")
	if _, err := InspectSeries(t.Context(), dir, unrelated, main); err == nil {
		t.Fatal("accepted unrelated histories")
	}
	write(".git/shallow", base+"\n")
	if _, err := InspectSeries(t.Context(), dir, base, main); err == nil || !strings.Contains(err.Error(), "complete history") {
		t.Fatal(err)
	}
}
