package workflow

import (
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func validateCleanupCoverage(series, report value.Map) error {
	commits, coverage := value.List(series["commits"]), value.List(report["coverage"])
	if report["series_digest"] != value.MustDigest(series) || report["outcome"] != "no_op" || len(commits) == 0 || len(coverage) != len(commits) || report["rewrite_groups"] != nil || report["blockers"] != nil && !value.Equal(report["blockers"], []any{}) {
		return errors.New("cleanup requires an unchanged, fully assessed series")
	}
	for i, raw := range coverage {
		row := value.Obj(raw)
		if row["commit"] != value.Obj(commits[i])["commit"] || !value.Text(row["reason"]) {
			return errors.New("cleanup requires ordered per-commit boundary and message reasons")
		}
	}
	return nil
}

func cleanupIdentity(series, report value.Map) value.Map {
	mapping := []any{}
	for _, raw := range value.List(series["commits"]) {
		id := value.Obj(raw)["commit"]
		mapping = append(mapping, value.Map{"commit": id, "sources": []any{id}})
	}
	return value.Map{"outcome": "no_op", "complete": true, "target": series["base"], "reviewed_head": series["head"], "final_head": series["head"], "reviewed_tree": series["tree"], "final_tree": series["tree"], "commit_count": len(mapping), "coverage": report["coverage"], "mapping": mapping}
}
