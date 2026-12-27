package config

import (
	"context"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDecisionConfigurationAdmissionPrecedenceAndCAS(t *testing.T) {
	t.Parallel()
	l := loader(t)
	p, _ := l.ScopePath("")
	original := value.Map{"skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 321}}}}
	if e := storage.Write(p, original); e != nil {
		t.Fatal(e)
	}
	r, e := l.ConfigureDecisionOptions(context.Background(), "", value.MustDigest(original), value.Map{"authority": value.Map{"authors": []any{"github:42"}}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = l.ConfigureDecisionOptions(context.Background(), "", value.MustDigest(original), value.Map{}); e == nil {
		t.Fatal("lost configuration CAS")
	}
	if _, e = l.ConfigureDecisionOptions(context.Background(), "github.com/o/r", value.MustDigest(value.Map{}), value.Map{"budget": 12, "authority": value.Map{"authors": []any{"user:99"}}}); e != nil {
		t.Fatal(e)
	}
	settings, e := l.Effective(RepoDecisions, "github.com/o/r", "", nil)
	if e != nil {
		t.Fatal(e)
	}
	if value.Int(settings.Options["budget"]) != 12 || value.List(value.Obj(settings.Options["authority"])["authors"])[0] != "user:99" {
		t.Fatal(settings)
	}
	ci, e := l.Effective("dk-workflows:dk-ci", "", "", nil)
	if e != nil || value.Int(ci.Options["timeout_seconds"]) != 321 {
		t.Fatal("unrelated settings lost", ci, e)
	}
	if _, e = l.ConfigureDecisionOptions(context.Background(), "", value.String(r["current"]), value.Map{"authority": value.Map{"kinds": []any{"code"}}}); e == nil {
		t.Fatal("automatic code authority upgrade admitted")
	}
}

func TestDecisionOptionsRequireObjectAndPreserveLegacySettings(t *testing.T) {
	t.Parallel()
	l := loader(t)
	path, err := l.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	processes := value.Map{"review": value.Map{"permissions": value.Map{"edit_architecture_decisions": true}}}
	raw := value.Map{"processes": processes, "skill_defaults": value.Map{RepoDecisions: value.Map{"options": value.Map{"budget": 20}}}}
	if err = storage.Write(path, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = l.ConfigureDecisionOptions(t.Context(), "", value.MustDigest(raw), nil); err == nil {
		t.Fatal("absent or non-object options cleared saved options")
	}
	if _, err = l.ConfigureDecisionOptions(t.Context(), "", value.MustDigest(raw), value.Map{}); err != nil {
		t.Fatal("explicit reset with legacy permissions failed", err)
	}
	got, err := storage.Read(path)
	if err != nil || !value.Equal(got["processes"], processes) || !value.Equal(value.Obj(value.Obj(got["skill_defaults"])[RepoDecisions])["options"], value.Map{}) {
		t.Fatal(got, err)
	}
}

func TestDomainCanonicalRepositoryIdentity(t *testing.T) {
	t.Parallel()
	l := loader(t)
	for _, skill := range []string{"dk-workflows:dk-pr-split", "dk-workflows:dk-commit-split", "dk-workflows:dk-pr-fix"} {
		paths := func(repo string) []string {
			t.Helper()
			_, paths, err := l.domain(skill, repo)
			if err != nil || len(paths) != 1 {
				t.Fatal(paths, err)
			}
			return paths
		}
		if !value.Equal(paths("GitHub.com/Owner/Repo"), paths("remote:github.com/owner/repo")) || value.Equal(paths("path:/Repo"), paths("path:/repo")) {
			t.Fatalf("incorrect domain resolution for %s", skill)
		}
	}
}
