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
	if len(Catalog()) != 31 {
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
