package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/configlayout"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestConfigurationRequestHistory(t *testing.T) {
	t.Parallel()
	l := loader(t)
	ctx := t.Context()
	root, _ := l.Locations.Path("tasks")
	dir := filepath.Join(root, "configuration-history")
	if _, err := l.RequestHistory(ctx, RequestFilter{Limit: 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("read created state")
	}
	const repo = "github.com/o/r"
	a, err := l.PrepareBatch("private", "Private original", repo, "", []any{value.Map{"domain": "completion", "scope": "repo", "action": "set", "value": "Do this"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.Admit(ctx, a); err != nil {
		t.Fatal(err)
	}
	a, err = l.PrepareOptions("shared", "Private options", "", "dk-workflows:dk-ci", value.Map{"timeout_seconds": 45})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.Admit(ctx, a); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if _, err := configlayout.PrivateGit(ctx, dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	for _, suffix := range []string{"1", "2"} {
		id := "cfg-" + strings.Repeat(suffix, 32)
		if err := storage.Write(filepath.Join(dir, id+".json"), value.Map{"id": id, "context": value.Map{"repository": "remote:" + repo}, "ask": "Private legacy", "status": "open", "operations": []any{value.Map{"domain": "rules", "scope": "repo"}}}); err != nil {
			t.Fatal(err)
		}
		git("add", id+".json")
		git("commit", "-qm", "record")
	}
	query := func(f RequestFilter, n int, more bool) []any {
		t.Helper()
		result, err := l.RequestHistory(ctx, f)
		rows := value.List(result["requests"])
		if err != nil || len(rows) != n || result["more"] != more {
			t.Fatal(result, err)
		}
		for _, raw := range rows {
			row := value.Obj(raw)
			if len(row) != 3 || row["reference"] == nil || row["id"] == nil || row["status"] == nil {
				t.Fatal(row)
			}
		}
		return rows
	}
	rows := query(RequestFilter{Limit: 1, Repository: repo}, 1, true)
	if value.Obj(rows[0])["id"] != "cfg-"+strings.Repeat("2", 32) {
		t.Fatal(rows)
	}
	query(RequestFilter{Limit: 20, Repository: "github.com/other/r"}, 1, false)
	query(RequestFilter{Limit: 20, Status: "applied"}, 2, false)
	query(RequestFilter{Limit: 20, Domain: "rules"}, 2, false)
	private := value.String(value.Obj(query(RequestFilter{Limit: 20, Domain: "completion"}, 1, false)[0])["id"])
	for _, n := range []int{0, 101} {
		if _, err := l.RequestHistory(ctx, RequestFilter{Limit: n}); err == nil {
			t.Fatal(n)
		}
	}
	for _, section := range []string{"ask", "operations", "decisions", "context", "progress"} {
		got, err := l.RequestSection(ctx, private, section)
		if err != nil || got[section] == nil || section != "ask" && got["ask"] != nil {
			t.Fatal(got, err)
		}
	}
	if _, err := l.RequestSection(ctx, a.ID, "ownership"); err == nil {
		t.Fatal("ownership disclosed")
	}
	if _, err := l.RequestSection(ctx, "../private", "ask"); err == nil {
		t.Fatal("foreign path")
	}
	shared := a.ID
	a, err = l.PrepareOptions("shared", "Other private options", repo, "dk-workflows:dk-ci", value.Map{"timeout_seconds": 48})
	if err != nil {
		t.Fatal(err)
	}
	a.ID = shared
	applied, err := l.Admit(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.RequestSection(ctx, shared, "ask"); err == nil {
		t.Fatal("ambiguous ID")
	}
	if err = storage.Write(value.String(applied["receipt"]), value.Map{}); err != nil {
		t.Fatal(err)
	}
	if _, err = l.RequestHistory(ctx, RequestFilter{Limit: 1}); err == nil {
		t.Fatal("damaged receipt")
	}
}
