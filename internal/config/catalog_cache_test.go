package config

import (
	"slices"
	"sync"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func expectedCatalog() []string {
	return []string{
		"dk-workflows:dk-alternatives-review", "dk-workflows:dk-asd-ste100",
		"dk-workflows:dk-ci", "dk-workflows:dk-ci-approve", "dk-workflows:dk-ci-flakes",
		"dk-workflows:dk-code-simplify", "dk-workflows:dk-commit-message", "dk-workflows:dk-commit-split",
		"dk-workflows:dk-config", DevelopSkill, "dk-workflows:dk-issue", "dk-workflows:dk-issue-alternatives",
		"dk-workflows:dk-plain-english", "dk-workflows:dk-pr-alternatives", "dk-workflows:dk-pr-approvers",
		"dk-workflows:dk-pr-decisions", "dk-workflows:dk-pr-description", "dk-workflows:dk-pr-feedback-address",
		"dk-workflows:dk-pr-feedback-read", "dk-workflows:dk-pr-feedback-reply", "dk-workflows:dk-pr-fix",
		"dk-workflows:dk-pr-iter", "dk-workflows:dk-pr-publish", "dk-workflows:dk-pr-review",
		"dk-workflows:dk-pr-review-alternatives", "dk-workflows:dk-pr-review-post", "dk-workflows:dk-pr-reviewers-run",
		"dk-workflows:dk-pr-split", "dk-workflows:dk-preferences", RepoDecisions, "dk-workflows:dk-repo-onboard", ValidationSkill,
	}
}

func TestCatalogReturnsIndependentSortedInventory(t *testing.T) {
	t.Parallel()
	first, second, want := Catalog(), Catalog(), expectedCatalog()
	if !slices.Equal(first, want) {
		t.Fatalf("catalog = %v, want %v", first, want)
	}
	first[0] = "test:poisoned"
	slices.Reverse(first)
	first = append(first, "test:appended")
	if !slices.Equal(second, want) || !slices.Equal(Catalog(), want) {
		t.Fatal("caller mutation changed another catalog")
	}
	for _, skill := range want {
		if !bundled(skill) {
			t.Errorf("catalog mutation removed membership for %s", skill)
		}
	}
}

func TestCatalogMembershipAndAliases(t *testing.T) {
	t.Parallel()
	for _, skill := range []string{"", "unqualified", "test:custom", "dk-workflows:dk-missing", "DK-workflows:dk-ci", "dk-workflows:DK-ci"} {
		if bundled(skill) {
			t.Errorf("unexpected membership for %q", skill)
		}
	}
	invalid := value.Map{"timeout_seconds": "invalid"}
	if err := ValidateOptions("dk-workflows:dk-ci", invalid); err == nil {
		t.Fatal("bundled options skipped validation")
	}
	for alias, canonical := range aliases {
		if bundled(alias) || !bundled(canonical) {
			t.Errorf("alias membership changed: %s -> %s", alias, canonical)
		}
		a, err := Defaults(alias)
		if err != nil {
			t.Fatal(err)
		}
		c, err := Defaults(canonical)
		if err != nil || !value.Equal(a, c) {
			t.Fatalf("alias defaults differ: %s: %v", alias, err)
		}
		if err := ValidateOptions(alias, invalid); err != nil {
			t.Fatalf("direct alias option behavior changed: %v", err)
		}
	}
	if err := ValidateOptions("test:custom", invalid); err != nil {
		t.Fatal(err)
	}
	if _, err := Defaults("unqualified"); err == nil {
		t.Fatal("malformed skill accepted")
	}
}

func TestCatalogDoesNotCacheMutableDefaults(t *testing.T) {
	t.Parallel()
	for _, skill := range []string{"dk-workflows:dk-pr-review", RepoDecisions, ValidationSkill, DevelopSkill, "test:custom"} {
		original, err := Defaults(skill)
		if err != nil || original == nil {
			t.Fatalf("%s: %v", skill, err)
		}
		want := value.Clone(original)
		original["poisoned"] = true
		if skill == "dk-workflows:dk-pr-review" {
			permissions := value.Obj(original["permissions"])
			permissions["push_commits"] = true
			value.Obj(permissions["merge_pr"])["enabled"] = true
			tasks := value.List(original["tasks"])
			value.Obj(value.Obj(tasks[0])["options"])["poisoned"] = true
			tasks[1] = "poisoned"
		}
		if skill == RepoDecisions {
			value.Obj(original["authority"])["authors"] = []any{"poisoned"}
			value.List(original["sources"])[0] = "poisoned"
		}
		next, err := Defaults(skill)
		if err != nil || !value.Equal(next, want) {
			t.Fatalf("%s defaults retained caller mutations: %v, %v", skill, next, err)
		}
	}
}

func TestCatalogConcurrentCallerMutations(t *testing.T) {
	t.Parallel()
	want := expectedCatalog()
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for range 50 {
				got := Catalog()
				if !slices.Equal(got, want) || !bundled(want[0]) || bundled("test:unknown") {
					t.Error("concurrent caller changed inventory or membership")
					return
				}
				got[0] = "test:poisoned"
				slices.Reverse(got)
			}
		})
	}
	workers.Wait()
}
