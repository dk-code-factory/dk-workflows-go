package config

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestSimplificationCall(t *testing.T) {
	t.Parallel()
	loader := Loader{Locations: storage.Locations{Home: t.TempDir()}}
	repo := "github.com/owner/repo"
	policy := value.Map{"enabled": true, "priority": "code-first", "allow_untouched_code": true, "reviewer": value.Map{"skill": Simplifier, "options": value.Map{"priority": "change-first", "allow_untouched_code": false}}}
	before := value.MustDigest(policy)
	reviewer, err := loader.SimplificationReviewer(policy, repo, "")
	if err != nil || reviewer.Role != "reviewer" || reviewer.Options["priority"] != "code-first" || reviewer.Options["allow_untouched_code"] != true || !strings.Contains(reviewer.Instructions, "directly related") || value.MustDigest(policy) != before {
		t.Fatal(reviewer, err)
	}
	path, err := loader.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(path, value.Map{"skill_defaults": value.Map{"example:review": value.Map{"instructions": "Use the local style guide."}}}); err != nil {
		t.Fatal(err)
	}
	policy["reviewer"], policy["priority"], policy["allow_untouched_code"] = "example:review", "change-first", false
	reviewer, err = loader.SimplificationReviewer(policy, repo, "")
	if err != nil || len(reviewer.Options) != 0 || !strings.Contains(reviewer.Instructions, "within changed hunks") || !strings.Contains(reviewer.Instructions, "read-only") || strings.Count(reviewer.Instructions, "local style guide") != 1 {
		t.Fatal(reviewer, err)
	}
	for _, bad := range []any{value.Map{"instructions": "Inspect code"}, value.Map{"skill": "example:review", "role": "implementation"}} {
		policy["reviewer"] = bad
		if _, err = loader.SimplificationReviewer(policy, repo, ""); err == nil {
			t.Fatal("invalid provider", bad)
		}
	}
}

func TestEffectiveSimplificationReviewer(t *testing.T) {
	t.Parallel()
	l := Loader{Locations: storage.Locations{Home: t.TempDir()}}
	for _, owner := range []string{"dk-workflows:dk-pr-review", "dk-workflows:dk-pr-fix"} {
		for _, enabled := range []bool{false, true} {
			for _, reviewer := range []any{
				value.Map{"skill": Simplifier, "options": value.Map{"priority": "wrong"}},
				value.Map{"skill": "example:external", "role": "implementation"},
			} {
				if _, err := l.Effective(owner, "github.com/o/r", "", value.Map{"simplification": value.Map{"enabled": enabled, "reviewer": reviewer}}); err == nil {
					t.Fatal(owner, enabled, reviewer)
				}
			}
			if _, err := l.Effective(owner, "github.com/o/r", "", value.Map{"simplification": value.Map{"enabled": enabled, "reviewer": "example:external"}}); err != nil {
				t.Fatal(err)
			}
		}
	}
}
