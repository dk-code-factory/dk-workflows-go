package config

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCatalogSkillsHaveResponsibilities(t *testing.T) {
	t.Parallel()
	for _, skill := range Catalog() {
		if err := ValidateRole(DefaultRole(skill)); err != nil {
			t.Errorf("%s has no valid responsibility: %v", skill, err)
		}
	}
	if DefaultRole("test:unknown") != "" {
		t.Fatal("invented a responsibility for an unknown skill")
	}
	if DefaultRole("dk-workflows:dk-pr-review-architect") != "reviewer" {
		t.Fatal("legacy skill alias lost its role")
	}
}

func TestInvocationRolesUseConfigurationPrecedence(t *testing.T) {
	t.Parallel()
	l := Loader{Locations: storage.Locations{Home: t.TempDir()}}
	for scope, role := range map[string]string{"": "analyst", "github.com/o/r": "verifier"} {
		path, _ := l.ScopePath(scope)
		if err := storage.Write(path, value.Map{"skill_defaults": value.Map{"test:custom": value.Map{"role": role}}}); err != nil {
			t.Fatal(err)
		}
	}
	for explicit, want := range map[string]string{"": "verifier", "reviewer": "reviewer"} {
		i, err := l.Configured(Invocation{Skill: "test:custom", Role: explicit, Options: value.Map{}}, "github.com/o/r", "")
		if err != nil || i.Role != want {
			t.Fatal(i, err, want)
		}
	}
	groups, _, err := l.Plan("dk-workflows:dk-pr-fix", "tasks", "", "", value.Map{"tasks": []any{value.Map{"instructions": "Verify the supplied finding", "role": "verifier"}}})
	if err != nil || groups[0][0].Role != "verifier" {
		t.Fatal(groups, err)
	}
}

func TestInvocationRejectsMissingPurposeAndInvalidRoleSyntax(t *testing.T) {
	t.Parallel()
	for _, role := range []any{"", "worker", "default", "agent", " ", "reviewer\n", "Review", "reviewer/implementation", "reviewer\x00", false} {
		if _, err := ParseInvocation(value.Map{"instructions": "Assess", "role": role}); err == nil {
			t.Errorf("invalid role admitted: %q", role)
		}
	}
}
