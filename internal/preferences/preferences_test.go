package preferences

import (
	"context"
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
