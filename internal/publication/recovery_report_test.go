package publication

import (
	"fmt"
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
