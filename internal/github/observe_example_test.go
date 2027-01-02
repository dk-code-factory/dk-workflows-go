package github

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestAlternatorShadowExample(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../examples/alternator-observe.json")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := value.Object(raw)
	catalog := clients.Catalog()
	if err != nil || len(catalog) != 7 || len(value.Obj(policy["repositories"])) != len(catalog) {
		t.Fatal("expected exactly the seven client repositories", err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := servicepolicy.Source{Path: filepath.Join(dir, "policy.json")}
	if err = os.WriteFile(source.Path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, client := range catalog {
		repo := client.Repository()
		gate, err := source.Admit(repo, t.TempDir())
		if err != nil {
			t.Fatal(repo, err)
		}
		p, err := gate.Current()
		if err != nil || p.Profile != "observe" || p.Merge != "disabled" || p.Releases != "disabled" || p.Issues != "disabled" || gate.CheckIntake() == nil {
			t.Fatal(repo, p, err)
		}
		for key, enabled := range p.Intake {
			if enabled {
				t.Fatal(repo, key)
			}
		}
		for key, enabled := range p.Permissions {
			if enabled {
				t.Fatal(repo, key)
			}
		}
		scope := permissions(p)
		if scope["issues"] != "read" || scope["pull_requests"] != "read" {
			t.Fatal(repo, scope)
		}
		for key, access := range scope {
			if access != "read" {
				t.Fatal(repo, key, access)
			}
		}
	}
	for _, repo := range []string{clients.Prefix + "future", "github.com/other/alternator-client-golang"} {
		if _, err := source.Admit(repo, t.TempDir()); err == nil {
			t.Fatal("unexpected admission", repo)
		}
	}
}
