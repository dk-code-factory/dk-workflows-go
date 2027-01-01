package preferences

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPrivatePreferenceHandoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	checkout := t.TempDir()
	loc := storage.Locations{Home: t.TempDir()}
	s, err := New(loc, checkout, "remote:github.com/o/r")
	if err != nil {
		t.Fatal(err)
	}
	proposal, err := s.Prepare(value.Map{"upsert": []any{pref("one")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Commit(ctx, proposal); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "private", "selection.json")
	request := value.Map{"mode": "review", "paths": []any{"src/a.go"}, "condition_context": "api"}
	pending, err := s.SaveHandoff(ctx, checkout, dst, request)
	if err != nil || pending["complete"] != false || pending["path"] != nil {
		t.Fatal(pending, err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("saved pending request")
	}
	answer := value.Map{"id": "one", "applicable": true, "paths": []any{"src/a.go"}, "reason": "API changed"}
	full := value.Merge(request, value.Map{"decisions": []any{answer}})
	saved, err := s.SaveHandoff(ctx, checkout, dst, full)
	if err != nil || saved["path"] != dst || saved["unchanged"] != false {
		t.Fatal(saved, err)
	}
	info, err := os.Stat(dst)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	s, err = New(loc, checkout, s.Repository)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.SaveHandoff(ctx, checkout, dst, request)
	if err != nil || replay["unchanged"] != true {
		t.Fatal(replay, err)
	}
	for _, patch := range []value.Map{{"mode": "implementation"}, {"paths": []any{"src/b.go"}}, {"condition_context": "changed"}} {
		got, err := s.SaveHandoff(ctx, checkout, dst, value.Merge(request, patch))
		if err != nil || got["complete"] != false || got["unchanged"] != false {
			t.Fatal(got, err)
		}
	}
	after, err := os.Stat(dst)
	if err != nil || !os.SameFile(info, after) {
		t.Fatal("replaced unchanged or pending file")
	}
	for _, patch := range []value.Map{{"previous": value.Map{}}, {"decisions": "bad"}, {"decisions": []any{answer, answer}}} {
		if _, err := s.SaveHandoff(ctx, checkout, dst, value.Merge(request, patch)); err == nil {
			t.Fatal(patch)
		}
	}
	previous, err := storage.Read(dst)
	if err != nil {
		t.Fatal(err)
	}
	previous["decisions"] = []any{answer, answer}
	if err := storage.Write(dst, previous); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveHandoff(ctx, checkout, dst, request); err == nil {
		t.Fatal("ambiguous decision reused")
	}
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{checkout, other, link} {
		if _, err := s.SaveHandoff(ctx, checkout, filepath.Join(root, "out.json"), full); err == nil {
			t.Fatal("wrote inside checkout", root)
		}
	}
}
