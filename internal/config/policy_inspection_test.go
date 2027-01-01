package config

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPRSizeInspection(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const repo = "github.com/o/r"
	const upstream = "github.com/base/r"
	apply := func(id, owner, scope string, change value.Map) {
		t.Helper()
		op := value.Merge(change, value.Map{"domain": "pr-size", "scope": scope})
		a, err := l.PrepareBatch(id, "Review size settings", owner, "", []any{op})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := l.Admit(t.Context(), a); err != nil {
			t.Fatal(err)
		}
	}
	inspect := func(scope string, threshold int, origin string) value.Map {
		t.Helper()
		report, err := l.PRSize(repo, upstream, scope)
		row := value.Obj(value.Obj(report["settings"])["added_lines_threshold"])
		if err != nil || row["source"] != origin || !value.Equal(row["value"], threshold) || report["fingerprint"] != value.MustDigest(report["sources"]) {
			t.Fatal(report, err)
		}
		return report
	}
	inspect("effective", 1000, "default")
	apply("user", repo, "user", value.Map{"action": "set", "value": value.Map{"added_lines_threshold": 55}})
	apply("base", upstream, "repo", value.Map{"action": "set", "value": value.Map{"added_lines_threshold": 66}})
	apply("local", repo, "repo", value.Map{"action": "set", "value": value.Map{"added_lines_threshold": 77, "split_related": "manual"}})
	inspect("user", 55, "user")
	inspect("upstream", 66, "upstream")
	inspect("repo", 77, "repo")
	before := inspect("effective", 77, "repo")
	apply("shadowed", repo, "user", value.Map{"action": "set", "value": value.Map{"added_lines_threshold": 33}})
	after := inspect("effective", 77, "repo")
	if before["fingerprint"] == after["fingerprint"] {
		t.Fatal("shadowed input omitted")
	}
	apply("reset", repo, "repo", value.Map{"action": "reset", "keys": []any{"added_lines_threshold"}})
	cleared := inspect("effective", 66, "upstream")
	if value.Obj(cleared["pr_size"])["split_related"] != "manual" {
		t.Fatal(cleared)
	}
	inspect("repo", 1000, "default")
	path, err := l.ScopePath(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(path, value.Map{"schema_version": 1, "skill_defaults": value.Map{sizeSkill: value.Map{"options": value.Map{"added_lines_threshold": 88}}}}); err != nil {
		t.Fatal(err)
	}
	override := inspect("effective", 88, "skill-configuration")
	if value.Obj(value.Obj(override["settings"])["added_lines_threshold"])["file"] != path {
		t.Fatal(override)
	}
	if _, err = l.PRSize(repo, "", "upstream"); err == nil {
		t.Fatal("invented missing upstream")
	}
}

func TestScopedCIExceptions(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const repo = "github.com/o/r"
	user, err := l.domainPath("ci-exceptions", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(user, value.Map{"identity": "user", "schema_version": 1, "entries": []any{}}); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"repo", "user", "effective"} {
		report, err := l.ScopedCIExceptions(repo, scope)
		if err != nil || report["configured"] != (scope != "repo") || report["fingerprint"] != value.MustDigest(report["sources"]) {
			t.Fatal(report, err)
		}
		if (len(value.List(report["sources"])) == 2) != (scope == "effective") {
			t.Fatal(report)
		}
	}
	if _, err := l.ScopedCIExceptions(repo, "upstream"); err == nil {
		t.Fatal("inherited upstream exception")
	}
}
