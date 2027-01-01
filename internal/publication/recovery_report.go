package publication

import (
	"errors"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
)

// RecoveryReport never includes approved bodies, credentials or response data.
func (j Journal) RecoveryReport(target string, supplied []any) ([]any, error) {
	rows := []any{}
	seen := map[string]bool{}
	add := func(op value.Map, path string) {
		if seen[path] {
			return
		}
		seen[path] = true
		row := value.Map{"operation": path, "status": op["status"], "kind": value.Obj(op["request"])["kind"]}
		switch op["status"] {
		case "prepared":
			row["action"] = "inspect_publication"
		case "pending":
			row["action"] = "reconcile_publication"
			d := diagnostics.Condition("publication_uncertain", path)
			// Construct the supported read-only command locally. Never copy argv
			// from a writable journal or bypass the owning managed workflow.
			request := value.Obj(op["request"])
			if value.Obj(request["approved"])["publication_authority"] == nil {
				argv := []string{"dk-workflows", "publication", "reconcile", "--operation", path}
				switch request["kind"] {
				case "ci-rerun":
					argv = retryReconcileArgs(value.String(request["target"]), path, value.Obj(request["approved"]))
				case "create-issue", "update-issue":
					argv = []string{"dk-workflows", "issue", "reconcile", "--repository", value.String(request["target"]), "--operation", path}
				case "commit-suggestion", "dismiss-suggestion":
					argv = []string{"dk-workflows", "suggestion", "reconcile", "--operation", path}
				}
				if value.Equal(op["reconcile_argv"], argv) {
					d["action"] = value.Map{"kind": "command", "argv": argv, "artifacts": []string{path}}
				}
			}
			row["diagnostic"] = d
		default:
			return
		}
		rows = append(rows, row)
	}
	if target != "" {
		operations, err := j.Operations(target)
		for _, op := range operations {
			add(op, value.String(op["operation"]))
		}
		if err != nil {
			rows = append(rows, value.Map{"action": "restore_evidence", "diagnostic": diagnostics.Condition("evidence_damaged", target)})
		}
	}
	for _, raw := range supplied {
		if !value.Text(raw) {
			return nil, errors.New("expected publication path")
		}
		path := value.String(raw)
		op, err := j.Load(path)
		if err != nil {
			rows = append(rows, value.Map{"action": "restore_evidence", "diagnostic": diagnostics.Failure(err, path)["diagnostic"]})
			continue
		}
		if !strings.EqualFold(value.String(value.Obj(op["request"])["target"]), normalizedTarget(target)) {
			return nil, errors.New("publication belongs to another subject")
		}
		add(op, path)
	}
	return rows, nil
}
