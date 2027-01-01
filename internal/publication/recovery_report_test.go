package publication

import (
	"fmt"
	"github.com/dk-code-factory/dk-workflows-go/internal/diagnostics"
	"os"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestPrivateRecoveryReport(t *testing.T) {
	t.Parallel()
	j := journal(t)
	target := "https://github.com/o/r/pull/1"
	op, err := j.Prepare(t.Context(), "edit-pr", target, value.Map{"head": "head"}, value.Map{"edit_pr": true, "body": "private edit"})
	if err != nil {
		t.Fatal(err)
	}
	path := value.String(op["operation"])
	inspect := func() value.Map {
		rows, err := j.RecoveryReport(target, []any{path})
		if err != nil || len(rows) != 1 || strings.Contains(fmt.Sprint(rows), "private edit") {
			t.Fatal(rows, err)
		}
		return value.Obj(rows[0])
	}
	if inspect()["action"] != "inspect_publication" {
		t.Fatal("lost prepared operation")
	}
	p := &publisher{ready: true, fail: true}
	if _, err = j.Execute(t.Context(), path, p, false); err == nil {
		t.Fatal("send should be uncertain")
	}
	row := inspect()
	d := value.Obj(row["diagnostic"])
	if !value.Equal(value.Obj(d["action"])["argv"], []string{"dk-workflows", "publication", "reconcile", "--operation", path}) || row["action"] != "reconcile_publication" || d["dispatched"] != true || d["outcome"] != "unknown" || p.sends != 1 {
		t.Fatal(row, p)
	}
}

func TestPublicationDiagnosticEnvelope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code, status string
		dispatched   any
	}{
		{"publication_uncertain", "unknown", true},
		{"artifact_storage", "unknown", nil},
		{"publication_not_ready", "unknown", nil},
		{"fresh_preparation_required", "blocked", false},
		{"publication_not_dispatched", "blocked", false},
	} {
		cause := fmt.Errorf("private details: %w", os.ErrNotExist)
		err := fmt.Errorf("private wrapper: %w", &Diagnostic{tc.code, "op.json", cause})
		for _, render := range []func(error, []string) value.Map{diagnostics.CLI, diagnostics.Preparation} {
			report := render(err, []string{"--payload", "request.json", "--operation=op.json", "--evidence=receipt.json", "--descriptor", "assignment.json", "--body", "private body"})
			d := value.Obj(report["diagnostic"])
			action := value.Obj(d["action"])
			if report["status"] != tc.status || d["outcome"] != tc.status || d["dispatched"] != tc.dispatched || d["code"] != tc.code || action["kind"] != "agent_task" || !value.Equal(action["artifacts"], []string{"op.json", "request.json", "receipt.json", "assignment.json"}) || strings.Contains(fmt.Sprint(report), "private details") || strings.Contains(fmt.Sprint(report), "private body") {
				t.Fatal(report)
			}
		}
	}
}
