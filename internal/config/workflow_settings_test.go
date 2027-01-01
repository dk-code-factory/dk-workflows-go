package config

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestWorkflowSettings(t *testing.T) {
	t.Parallel()
	l := Loader{Locations: storage.Locations{Home: t.TempDir()}}
	const repo = "github.com/o/r"
	const parent = "github.com/o/upstream"
	put := func(scope string, raw value.Map) {
		t.Helper()
		path, err := l.ScopePath(scope)
		if err != nil {
			t.Fatal(err)
		}
		if err := storage.Write(path, raw); err != nil {
			t.Fatal(err)
		}
	}
	sparse, err := l.WorkflowSettings(repo, parent, false)
	if err != nil || len(value.Obj(sparse["settings"])) != 0 || len(value.List(sparse["sources"])) != 0 {
		t.Fatal(sparse, err)
	}
	put("", value.Map{"processes": value.Map{"custom": value.Map{"coordinator": "example:check"}}})
	put(parent, value.Map{"processes": value.Map{"pr-fix": value.Map{"limits": value.Map{"review_cycles": 2}}}})
	put(repo, value.Map{"skill_defaults": value.Map{"dk-workflows:dk-pr-fix": value.Map{"options": value.Map{"finalizers": []any{}}}}})
	result, err := l.WorkflowSettings(repo, parent, true)
	if err != nil {
		t.Fatal(err)
	}
	processes := value.Obj(value.Obj(result["settings"])["processes"])
	fix := value.Obj(processes["pr-fix"])
	if len(value.List(result["sources"])) != 3 || len(processes) != 7 || value.Int(value.Obj(fix["limits"])["review_cycles"]) != 2 || !value.Equal(fix["finalizers"], []any{}) || value.Obj(value.Obj(processes["pr-iter"])["routes"])["own_pr"] != "pr-fix" {
		t.Fatal(fix)
	}
	put(repo, value.Map{"processes": value.Map{"missing": value.Map{"tasks": value.Map{}}}})
	if _, err := l.WorkflowSettings(repo, parent, true); err == nil {
		t.Fatal("missing coordinator")
	}
	if _, err := l.WorkflowSettings(repo, parent, false); err != nil {
		t.Fatal(err)
	}
	put(repo, value.Map{"processes": value.Map{"pr-iter": value.Map{"routes": value.Map{"own_pr": "absent"}}}})
	if _, err := l.WorkflowSettings(repo, parent, true); err == nil {
		t.Fatal("unknown route")
	}
}
