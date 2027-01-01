package preferences

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func pref(id string) value.Map {
	return value.Map{"id": id, "owner": value.Map{"type": "user"}, "prompt": "Use explicit errors", "scope": value.Map{"include": []any{value.Map{"type": "glob", "path": "src/**/*.go"}}, "exclude": []any{value.Map{"type": "directory", "path": "src/generated"}}, "condition": "Only public API changes"}}
}
func TestCatalogRevisionsReuseAndConditions(t *testing.T) {
	t.Parallel()
	s, e := New(storage.Locations{Home: t.TempDir()}, "", "remote:github.com/o/r")
	if e != nil {
		t.Fatal(e)
	}
	proposal, e := s.Prepare(value.Map{"upsert": []any{pref("one")}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Commit(context.Background(), proposal); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Commit(context.Background(), proposal); e == nil {
		t.Fatal("stale revision accepted")
	}
	duplicate, e := s.Prepare(value.Map{"upsert": []any{pref("two")}})
	if e != nil {
		t.Fatal(e)
	}
	if len(value.List(duplicate["reused"])) != 1 {
		t.Fatal("equivalent preference duplicated", duplicate)
	}
	if _, e = s.Commit(context.Background(), duplicate); e != nil {
		t.Fatal(e)
	}
	paths := []any{value.Map{"old_path": "src/old.go", "new_path": "src/new.go"}, "src/generated/a.go"}
	initial, e := s.Handoff("review", paths, "API changed", nil, nil)
	if e != nil || initial["complete"] != false {
		t.Fatal(initial, e)
	}
	decision := value.Map{"id": "one", "applicable": true, "paths": []any{"src/new.go", "src/old.go"}, "reason": "exported API changed"}
	completed, e := s.Handoff("review", paths, "API changed", nil, []any{decision})
	if e != nil || completed["complete"] != true {
		t.Fatal(completed, e)
	}
	if resumed, e := s.Handoff("review", paths, "API changed", value.Obj(completed["handoff"]), nil); e != nil || resumed["complete"] != true {
		t.Fatal("unchanged condition was not reused", resumed, e)
	}
	if changed, e := s.Handoff("review", paths, "implementation only", value.Obj(completed["handoff"]), nil); e != nil || changed["complete"] != false {
		t.Fatal("stale semantic decision reused", changed, e)
	}
}
func TestScopeGlobsAndForeignOwners(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{{"src/**/*.go", "src/a.go", true}, {"src/**/*.go", "src/nested/a.go", true}, {"*.go", "src/a.go", false}, {"[!a]*.go", "b.go", true}, {"[!a]*.go", "a.go", false}} {
		if got := Matches(value.Map{"type": "glob", "path": c.pattern}, c.path); got != c.want {
			t.Errorf("%s %s = %v", c.pattern, c.path, got)
		}
	}
	for _, p := range []string{"../x", "a//b", "a/./b", "/etc/x", "C:/x", "a\\b"} {
		if RelativePath(p, false) == nil {
			t.Errorf("accepted %s", p)
		}
	}
	s, e := New(storage.Locations{Home: t.TempDir()}, "", "remote:github.com/o/r")
	if e != nil {
		t.Fatal(e)
	}
	foreign := pref("foreign")
	foreign["owner"] = value.Map{"type": "repo", "repository": "remote:github.com/other/repo"}
	if _, e = s.Prepare(value.Map{"upsert": []any{foreign}}); e == nil {
		t.Fatal("foreign preference admitted")
	}
}

func TestPrepareRequiresChangesObject(t *testing.T) {
	t.Parallel()
	s, err := New(storage.Locations{Home: t.TempDir()}, "", "remote:github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	if proposal, err := s.Prepare(nil); err == nil || proposal != nil {
		t.Fatal("missing changes produced a proposal", proposal, err)
	}
	if _, err := s.Prepare(value.Map{}); err != nil {
		t.Fatal("explicit empty object should remain a no-op", err)
	}
}

func TestGlobLeadingCaretIsLiteral(t *testing.T) {
	t.Parallel()
	selector := value.Map{"type": "glob", "path": "[^a].go"}
	for name, want := range map[string]bool{"^.go": true, "a.go": true, "b.go": false, `\.go`: false} {
		if got := Matches(selector, name); got != want {
			t.Errorf("glob matched %q = %t, want %t", name, got, want)
		}
	}
}

// Port the admission and selection cases from the pinned tests/test_preferences.py.
func TestPreferenceCommitRevalidatesMetadata(t *testing.T) {
	t.Parallel()
	s, err := New(storage.Locations{Home: t.TempDir()}, "", "remote:github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := s.Prepare(value.Map{"upsert": []any{pref("one")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []any{nil, false, "one", []any{nil}, []any{value.Map{"id": "one"}}, []any{value.Map{"proposed_id": "two", "id": false}}, []any{value.Map{"proposed_id": "", "id": "one"}}, []any{value.Map{"proposed_id": "two", "id": "one", "extra": "ignored"}}} {
		proposal["reused"] = bad
		if _, err = s.Commit(t.Context(), proposal); err == nil {
			t.Fatalf("accepted malformed reuse metadata %#v", bad)
		}
		if _, err = os.Stat(s.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("invalid proposal touched catalog: %v", err)
		}
	}
	delete(proposal, "reused")
	if _, err = s.Commit(t.Context(), proposal); err != nil {
		t.Fatal(err)
	}
}

func TestPreferenceScopesAndRenames(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	s, err := New(loc, "", "remote:github.com/owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(loc, "", "remote:github.com/owner/other")
	if err != nil {
		t.Fatal(err)
	}
	s.Defaults = []any{"review"}
	personal := pref("personal")
	personal["scope"] = value.Map{"include": []any{value.Map{"type": "directory", "path": "tests"}}, "exclude": []any{value.Map{"type": "directory", "path": "tests/generated"}}}
	repo := pref("repo")
	repo["owner"] = value.Map{"type": "repo", "repository": s.Repository}
	repo["scope"] = value.Map{"include": []any{value.Map{"type": "file", "path": "old/name.py"}}}
	proposal, err := s.Prepare(value.Map{"upsert": []any{personal, repo}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Commit(t.Context(), proposal); err != nil {
		t.Fatal(err)
	}
	s.Defaults = []any{"implementation"}
	repo["prompt"] = "Check old API compatibility."
	proposal, err = s.Prepare(value.Map{"upsert": []any{repo}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Commit(t.Context(), proposal); err != nil {
		t.Fatal(err)
	}
	paths := []any{"tests/a.py", "tests/generated/a.py", "Tests/b.py", value.Map{"old_path": "old/name.py", "new_path": "new/name.py"}}
	for _, tc := range []struct {
		store    Store
		mode     string
		expected []any
	}{{s, "review", []any{"tests/a.py", "old/name.py"}}, {other, "review", []any{"tests/a.py"}}, {s, "implementation", []any{}}} {
		result, err := tc.store.Resolve(tc.mode, paths)
		if err != nil {
			t.Fatal(err)
		}
		selected := []any{}
		for _, r := range value.List(result["records"]) {
			selected = append(selected, value.List(value.Obj(r)["paths"])...)
		}
		if !value.Equal(selected, tc.expected) {
			t.Fatal(tc.mode, result)
		}
	}
}

func TestPreferenceDeepGlob(t *testing.T) {
	t.Parallel()
	path := strings.Repeat("a/", 1100) + "file.py"
	for pattern, want := range map[string]bool{"**/file.py": true, "**/missing.py": false, "**/a/**/file.py": true, "**/**/FILE.py": false} {
		if Matches(value.Map{"type": "glob", "path": pattern}, path) != want {
			t.Error(pattern)
		}
	}
}

func TestPreferenceInspection(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	a, _ := New(loc, "", "remote:github.com/o/a")
	b, _ := New(loc, "", "remote:github.com/o/b")
	local := pref("local")
	local["owner"] = value.Map{"type": "repo", "repository": a.Repository}
	proposal, err := a.Prepare(value.Map{"upsert": []any{local}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Commit(t.Context(), proposal); err != nil {
		t.Fatal(err)
	}
	if _, err = b.Show("local"); err == nil {
		t.Fatal("cross-repository preference")
	}
	record, err := a.Show("local")
	if err != nil {
		t.Fatal(err)
	}
	text, err := Render(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"local", a.Repository, "implementation, review", "src/**/*.go", "src/generated", "Only public API changes", "Use explicit errors"} {
		if !strings.Contains(text, part) {
			t.Fatal(part, text)
		}
	}
	removal, err := a.Prepare(value.Map{"remove": []any{"local"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Commit(t.Context(), removal); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Show("local"); err == nil {
		t.Fatal("removed preference still shown")
	}
}

func TestPreferenceRemoval(t *testing.T) {
	t.Parallel()
	loc := storage.Locations{Home: t.TempDir()}
	a, _ := New(loc, "", "remote:github.com/o/a")
	b, _ := New(loc, "", "remote:github.com/o/b")
	local := pref("local")
	local["owner"] = value.Map{"type": "repo", "repository": a.Repository}
	p, err := a.Prepare(value.Map{"upsert": []any{local, pref("global")}})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := a.Commit(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	remove := func(store Store, input value.Map) error {
		proposal, err := store.RemovalProposal(input)
		if err != nil {
			return err
		}
		_, err = store.Commit(t.Context(), proposal)
		return err
	}
	both := value.Map{"revision": 1, "ids": []any{"global", "local"}}
	if remove(b, both) == nil {
		t.Fatal("foreign removal")
	}
	for _, bad := range []value.Map{
		{"revision": 1, "ids": []any{}},
		{"revision": 1, "ids": []any{"global"}, "repository": a.Repository},
		{"revision": 1, "ids": []any{"global", "unknown"}},
		{"revision": 1, "ids": []any{"global", "global"}},
		{"revision": 0, "ids": []any{"global"}},
	} {
		if remove(a, bad) == nil {
			t.Fatal(bad)
		}
	}
	if err := remove(a, both); err != nil {
		t.Fatal(err)
	}
	current, err := a.List()
	if err != nil || len(value.List(current["records"])) != 0 || value.Int(current["revision"]) != 2 {
		t.Fatal(current, err)
	}
	text, err := Render(saved)
	if err != nil || !strings.Contains(text, "### local") || !strings.Contains(text, "### global") {
		t.Fatal(text, err)
	}
}

func TestPreferenceReadback(t *testing.T) {
	t.Parallel()
	s, err := New(storage.Locations{Home: t.TempDir()}, "", "remote:github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	commit := func(changes value.Map) value.Map {
		t.Helper()
		proposal, err := s.Prepare(changes)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := s.Commit(t.Context(), proposal)
		if err != nil {
			t.Fatal(err)
		}
		return value.Obj(saved["confirmation"])
	}
	unrelated := pref("unrelated")
	unrelated["prompt"] = "Separate instruction"
	obsolete := pref("obsolete")
	obsolete["prompt"] = "Old instruction"
	commit(value.Map{"upsert": []any{pref("original"), unrelated, obsolete}})
	added := pref("added")
	added["prompt"] = "Keep public examples"
	got := commit(value.Map{"upsert": []any{added, pref("duplicate")}, "remove": []any{"obsolete"}})
	text := value.String(got["markdown"])
	if !value.Equal(got["revision"], 2) || !value.Equal(got["removed"], []any{"obsolete"}) || !strings.Contains(text, "### original") || !strings.Contains(text, "### added") || strings.Contains(text, "duplicate") || strings.Contains(text, "Separate instruction") || strings.Contains(text, "Old instruction") {
		t.Fatal(got)
	}
	got = commit(value.Map{"remove": []any{"added"}})
	if got["markdown"] != "" || !value.Equal(got["removed"], []any{"added"}) {
		t.Fatal(got)
	}
	reuse, err := s.Prepare(value.Map{"upsert": []any{pref("duplicate")}})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := s.CommitChecked(t.Context(), reuse, func() error { return os.Remove(s.Path) }); err == nil || result != nil || !strings.Contains(err.Error(), "readback failed") {
		t.Fatal("reported unverified preference", result, err)
	}
}
