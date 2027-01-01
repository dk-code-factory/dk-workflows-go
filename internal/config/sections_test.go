package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSelectedSettingsSections(t *testing.T) {
	t.Parallel()
	l := Loader{Locations: storage.Locations{Home: t.TempDir()}}
	dir := t.TempDir()
	const repo, parent, pr = "github.com/o/r", "github.com/u/r", "https://github.com/o/r/pull/1"
	read := func(url string, sections ...string) (value.Map, error) {
		return l.Sections(t.Context(), dir, repo, parent, url, "effective", sections)
	}
	put := func(name, owner, raw string) {
		t.Helper()
		path, err := l.domainPath(name, owner)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, names := range [][]string{nil, {"unknown"}, {"completion", "completion"}, {"pr-partition"}} {
		if _, err := read("", names...); err == nil {
			t.Fatal(names)
		}
	}
	if _, err := read("https://github.com/x/r/pull/1", "pr-partition"); err == nil {
		t.Fatal("foreign PR")
	}
	path, _ := l.admissionPath(repo, "instruction-sources")
	if err := storage.Write(path, value.Map{"version": 1, "repository": repo, "policy": value.Map{"mode": "human", "include": []any{}, "exclude": []any{}}}); err != nil {
		t.Fatal(err)
	}
	got, err := read(pr, "instruction-sources", "workflow", "commit-policy", "pr-size", "ci-exceptions", "pr-partition", "preferences", "completion")
	if err != nil || len(got) != 8 || !value.Text(value.Obj(value.Obj(got["completion"])["value"])["prompt"]) {
		t.Fatal(got, err)
	}
	put("drafting", "", `{"description":{"skill":"team:base"},"other":{"skill":"team:other"}}`)
	put("drafting", parent, `{"description":{"skill":"team:parent"},"third":{"skill":"team:third"}}`)
	put("drafting", repo, `{"description":{"skill":"team:repo"}}`)
	put("rules", parent, `{"rules":["parent"]}`)
	put("rules", repo, `{"rules":[]}`)
	put("completion", repo, " ")
	got, err = read("", "rules", "drafting")
	if err != nil || len(got) != 2 || value.Obj(got["rules"])["source"] != domainIdentity(parent) {
		t.Fatal(got, err)
	}
	drafting := value.Obj(got["drafting"])
	for role, owner := range map[string]string{"description": repo, "other": "", "third": parent} {
		if value.Obj(value.Obj(drafting["sources"])[role])["source"] != domainIdentity(owner) {
			t.Fatal(drafting)
		}
	}
	if value.Obj(value.Obj(drafting["value"])["description"])["skill"] != "team:repo" {
		t.Fatal(drafting)
	}
	if _, err := read("", "completion"); err == nil {
		t.Fatal("malformed prompt")
	}
	put("completion", repo, "Exact.\n")
	put("completion", parent, "\x00")
	got, err = read("", "completion")
	if err != nil || value.Obj(value.Obj(got["completion"])["value"])["prompt"] != "Exact.\n" {
		t.Fatal(got, err)
	}
}

func TestPolicySectionScopes(t *testing.T) {
	t.Parallel()
	l := loader(t)
	dir := t.TempDir()
	const repo = "github.com/o/r"
	read := func(scope string, names ...string) (value.Map, error) {
		return l.Sections(t.Context(), dir, repo, "github.com/up/r", "", scope, names)
	}
	for _, name := range []string{"workflow", "preferences", "pr-partition", "instruction-sources"} {
		if _, err := read("user", name); err == nil {
			t.Fatal(name)
		}
	}
	if _, err := read("upstream", "rules"); err == nil {
		t.Fatal("unknown scope")
	}
	sections := []string{"rules", "drafting", "completion", "commit-policy", "pr-size", "ci-exceptions"}
	for _, scope := range []string{"user", "repo"} {
		ops := []any{}
		for name, v := range map[string]any{
			"rules":         value.Map{"rules": []any{scope}},
			"drafting":      value.Map{scope: value.Map{"skill": "team:writer"}},
			"completion":    scope,
			"commit-policy": value.Map{"prompt": scope},
		} {
			ops = append(ops, value.Map{"scope": scope, "domain": name, "action": "set", "value": v})
		}
		a, err := l.PrepareBatch("set-"+scope, "Save settings", repo, "", ops)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = l.Admit(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		if scope == "user" {
			got, err := read("repo", sections...)
			if err != nil || value.Obj(got["rules"])["source"] != "default" || value.Obj(got["completion"])["source"] != "default" {
				t.Fatal(got, err)
			}
		}
	}
	for _, scope := range []string{"user", "repo", "effective"} {
		got, err := read(scope, sections...)
		if err != nil || len(got) != len(sections) {
			t.Fatal(got, err)
		}
		want, count := scope, 1
		if scope == "effective" {
			want, count = "repo", 2
		}
		roles := value.Obj(value.Obj(got["drafting"])["value"])
		if len(roles) != count || roles[want] == nil {
			t.Fatal(roles)
		}
		for _, name := range []string{"completion", "commit-policy"} {
			if value.Obj(value.Obj(got[name])["value"])["prompt"] != want {
				t.Fatal(name, got[name])
			}
		}
		if !value.Equal(value.Obj(value.Obj(got["rules"])["value"])["rules"], []any{want}) {
			t.Fatal(got["rules"])
		}
	}
}
