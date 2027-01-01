package workflow

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCleanupCoverage(t *testing.T) {
	t.Parallel()
	series := value.Map{"base": "base", "head": "b", "tree": "tree", "commits": []any{value.Map{"commit": "a"}, value.Map{"commit": "b"}}}
	a := value.Map{"commit": "a", "reason": "Isolates the service change."}
	b := value.Map{"commit": "b", "reason": "Documents the new flag."}
	report := value.Map{"series_digest": value.MustDigest(series), "outcome": "no_op", "coverage": []any{a, b}}
	if err := validateCleanupCoverage(series, report); err != nil {
		t.Fatal(err)
	}
	result := cleanupIdentity(series, report)
	if !value.Equal(result["mapping"], []any{value.Map{"commit": "a", "sources": []any{"a"}}, value.Map{"commit": "b", "sources": []any{"b"}}}) || result["final_tree"] != "tree" {
		t.Fatal(result)
	}
	for _, bad := range []value.Map{{"coverage": []any{a}}, {"coverage": []any{b, a}}, {"coverage": []any{a, a}}, {"coverage": []any{a, value.Map{"commit": "b"}}}, {"series_digest": "old"}, {"outcome": "prepared"}, {"blockers": []any{"wrong attribution"}}, {"rewrite_groups": []any{a}}} {
		if err := validateCleanupCoverage(series, value.Merge(report, bad)); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestScopedCleanupPolicy(t *testing.T) {
	t.Parallel()
	l := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	r := Runtime{Engine: &Engine{Config: l}, Repository: "github.com/owner/repo"}
	path, err := l.ScopePath(r.Repository)
	if err != nil {
		t.Fatal(err)
	}
	policy := value.Map{"prompt": `{"subject_prefix":"feature: "}`}
	if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{splitSkill: value.Map{"options": value.Map{"policy": policy}}}}); err != nil {
		t.Fatal(err)
	}
	rules, original, err := r.commitSettings()
	if err != nil || rules.SubjectPrefix != "feature: " {
		t.Fatal(rules, err)
	}
	rules, fresh, err := r.scopedCommitSettings(value.Map{"max_passes": 1, "policy": nil})
	if err != nil || rules.SubjectPrefix != "" || original == fresh {
		t.Fatal(rules, err)
	}
	if _, _, err = r.scopedCommitSettings(value.Map{"max_passes": 6}); err == nil {
		t.Fatal("accepted six passes")
	}
}
