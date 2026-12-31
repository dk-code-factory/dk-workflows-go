package config

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScopeRejectsOverflowingJSONNumbers(t *testing.T) {
	t.Parallel()
	l := loader(t)
	p, err := l.ScopePath("")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(p, []byte(`{"extensions":{"value":1e1000}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = l.Effective("dk-workflows:dk-ci", "github.com/o/r", "", nil); err == nil || !strings.Contains(err.Error(), "invalid JSON number") {
		t.Fatalf("expected numeric input error, got %v", err)
	}
}

func TestIntegralDecimalOptionsRetainTheirValue(t *testing.T) {
	t.Parallel()
	options, err := value.Object([]byte(`{"timeout_seconds":600.0,"pending_extension_seconds":6e2,"max_pending_extensions":0}`))
	if err != nil {
		t.Fatal(err)
	}
	r, err := loader(t).Effective("dk-workflows:dk-ci", "github.com/o/r", "", options)
	if err != nil {
		t.Fatal(err)
	}
	if value.Int(r.Options["timeout_seconds"]) != 600 || value.Int(r.Options["pending_extension_seconds"]) != 600 {
		t.Fatal("lost integral decimal CI duration", r.Options)
	}
}

func loader(t *testing.T) Loader {
	t.Helper()
	root := t.TempDir()
	return Loader{storage.Locations{Home: root, Env: func(s string) string { return filepath.Join(root, s) }}}
}
func TestAllBundledSchemasAndDefaults(t *testing.T) {
	t.Parallel()
	if len(Catalog()) != 32 {
		t.Fatal("missing skills")
	}
	for _, skill := range Catalog() {
		t.Run(skill, func(t *testing.T) {
			t.Parallel()
			if _, e := Defaults(skill); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestExistingScopesPrecedenceAndEmptyPlan(t *testing.T) {
	t.Parallel()
	l := loader(t)
	repo := "github.com/o/r"
	upstream := "github.com/up/r"
	write := func(scope string, m value.Map) {
		p, e := l.ScopePath(scope)
		if e != nil {
			t.Fatal(e)
		}
		if e = storage.Write(p, m); e != nil {
			t.Fatal(e)
		}
	}
	write("", value.Map{"schema_version": 1, "skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 100}}}})
	write(upstream, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 200}}}})
	write(repo, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-ci": value.Map{"options": value.Map{"timeout_seconds": 300}}, "dk-workflows:dk-pr-fix": value.Map{"options": value.Map{"finalizers": []any{}}}}})
	r, e := l.Effective("dk-workflows:dk-ci", repo, upstream, value.Map{"timeout_seconds": 400})
	if e != nil {
		t.Fatal(e)
	}
	if value.Int(r.Options["timeout_seconds"]) != 400 || r.Provenance["timeout_seconds"] != "invocation" {
		t.Fatal(r)
	}
	r, e = l.Effective("dk-workflows:dk-pr-fix", repo, upstream, nil)
	if e != nil {
		t.Fatal(e)
	}
	if len(value.List(r.Options["finalizers"])) != 0 {
		t.Fatal("restored omitted finalizers")
	}
}
func TestDamagedScopeNeverFallsBack(t *testing.T) {
	t.Parallel()
	l := loader(t)
	p, _ := l.ScopePath("")
	if e := storage.Write(p, value.Map{"schema_version": 99}); e != nil {
		t.Fatal(e)
	}
	if _, e := l.Effective("dk-workflows:dk-ci", "github.com/o/r", "", nil); e == nil {
		t.Fatal("ignored unsupported scope")
	}
}

func TestLegacyOwnershipRoutesResolveConfiguredCoordinators(t *testing.T) {
	t.Parallel()
	l := loader(t)
	p, _ := l.ScopePath("")
	if err := storage.Write(p, value.Map{"processes": value.Map{"pr-iter": value.Map{"routes": value.Map{"own_pr": "custom-fix"}}, "custom-fix": value.Map{"coordinator": value.Map{"skill": "dk-workflows:dk-pr-fix", "options": value.Map{"finalizers": []any{}}}}}}); err != nil {
		t.Fatal(err)
	}
	settings, err := l.Effective("dk-workflows:dk-pr-iter", "github.com/o/r", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	route := value.Obj(value.Obj(settings.Options["routes"])["own_pr"])
	if route["skill"] != "dk-workflows:dk-pr-fix" || len(value.List(value.Obj(route["options"])["finalizers"])) != 0 {
		t.Fatal(route)
	}
}

func TestScopePathsPreserveLocalCaseAndFoldRemoteCase(t *testing.T) {
	t.Parallel()
	l := loader(t)
	upper, _ := l.ScopePath("path:/work/Project")
	lower, _ := l.ScopePath("path:/work/project")
	if upper == lower {
		t.Fatal("distinct local paths share configuration")
	}
	a, _ := l.ScopePath("GitHub.com/Owner/Repo")
	b, _ := l.ScopePath("github.com/owner/repo")
	if a != b {
		t.Fatal("remote configuration identity changed")
	}
}

func TestScopeRemoteAliasesShareSettingsAndHistory(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const repo = "github.com/owner/repo"
	path, err := l.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	root, err := l.Locations.Path("tasks")
	if err != nil {
		t.Fatal(err)
	}
	before := value.Map{}
	for i, scope := range []string{"remote:GitHub.com/Owner/Repo", repo} {
		digest := value.MustDigest(before)
		if _, err = l.ConfigureDecisionOptions(t.Context(), scope, digest, value.Map{"budget": i + 1}); err != nil {
			t.Fatal(err)
		}
		saved, err := storage.Read(filepath.Join(root, "configuration-history", value.MustDigest(path), digest+".json"))
		if err != nil || !value.Equal(saved, before) {
			t.Fatal("lost shared preimage", saved, err)
		}
		before, err = storage.Read(path)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestScopePreservesLegacyPrefixedRepositoryFile(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const repo = "github.com/owner/repo"
	path, err := l.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(filepath.Dir(path), value.MustDigest("remote:"+repo)+".json")
	if err = storage.Write(legacy, value.Map{"validation": value.Map{"constraints": []any{"no_local_broad"}}}); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{repo, "remote:" + repo} {
		p, err := l.Validation(scope, "", nil)
		if err != nil || len(p.Constraints) != 1 || p.Constraints[0].Source != legacy {
			t.Fatal(p, err)
		}
	}
	if err = storage.Write(path, value.Map{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = l.ReadScope(repo); err == nil {
		t.Fatal("conflicting legacy scope silently ignored")
	}
}

func TestAccountUniquenessNormalizesIntegralNumbers(t *testing.T) {
	t.Parallel()
	for _, number := range []string{"1.0", "1e0"} {
		options, err := value.Object([]byte(`{"personal_accounts":[{"host":"github.com","id":1},{"host":"GITHUB.COM","id":` + number + `}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = loader(t).Effective("dk-workflows:dk-pr-iter", "", "", options); err == nil || !strings.Contains(err.Error(), "unique per host/account") {
			t.Fatal("duplicate account admitted", err)
		}
	}
}

func TestConfiguredAliasResolvesCanonicalMetadata(t *testing.T) {
	t.Parallel()
	l := loader(t)
	for alias, canonical := range aliases {
		writeInvocationScope(t, l, "", value.Map{"skill_defaults": value.Map{alias: value.Map{"instructions": "Use scoped instructions"}}})
		got, err := l.Configured(Invocation{Skill: alias, Options: value.Map{}}, "", "")
		if err != nil || got.Skill != canonical || got.Instructions != "Use scoped instructions" {
			t.Fatal(alias, got, err)
		}
	}
}

func TestLegacyAlternativeOptionsAndConflicts(t *testing.T) {
	t.Parallel()
	old := value.Map{"architecture": value.Map{"enabled": true}, "permissions": value.Map{"edit_architecture_decisions": true}}
	got, err := normalizedOptions("dk-workflows:dk-pr-review", old)
	if err != nil || value.Obj(got["alternatives"])["enabled"] != true || value.Obj(got["permissions"])["edit_alternatives_decisions"] != true || got["architecture"] != nil {
		t.Fatal(got, err)
	}
	old["alternatives"] = value.Map{"enabled": false}
	if _, err := normalizedOptions("dk-workflows:dk-pr-review", old); err == nil {
		t.Fatal("conflicting legacy settings accepted")
	}
}
