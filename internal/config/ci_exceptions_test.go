package config

import (
	"path/filepath"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestCIExceptionSettings(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const repo = "github.com/o/r"
	const parent = "github.com/base/r"
	const id = "ci-840ab3fefe6cbcdd"
	fields := value.Map{"kind": "pipeline", "workflow": ".github/workflows/test.yml", "job": nil, "test": nil, "signature": nil, "reason": "Explicit exception."}
	op := value.Map{"scope": "repo", "domain": "ci-exceptions", "action": "add", "value": fields}
	apply := func(key string, operation value.Map) {
		t.Helper()
		a, err := l.PrepareBatch(key, "Review CI exceptions", repo, parent, []any{operation})
		if err != nil {
			t.Fatal(err)
		}
		preview, err := l.ReviewContext(a, repo, parent)
		if err != nil || len(value.List(preview["decisions"])) == 0 {
			t.Fatal(preview, err)
		}
		if _, err = l.Admit(t.Context(), a); err != nil {
			t.Fatal(err)
		}
	}
	other, _ := l.domainPath("ci-exceptions", parent)
	if err := storage.Atomic(other, []byte("unrelated CI settings")); err != nil {
		t.Fatal(err)
	}
	apply("original", op)
	fields["reason"] = "Updated reason"
	apply("updated", op)
	snapshot, err := l.DomainSnapshot([]string{"ci-exceptions"}, repo, parent)
	if err != nil {
		t.Fatal(err)
	}
	layers := value.Obj(snapshot["ci-exceptions"])
	saved := value.Obj(value.Obj(layers["repo"])["value"])
	if layers["upstream"] != nil || saved["identity"] != "remote:"+repo || !value.Equal(saved["entries"], []any{value.Merge(fields, value.Map{"id": id})}) {
		t.Fatal(layers)
	}
	remove := value.Map{"scope": "repo", "domain": "ci-exceptions", "action": "remove", "id": id}
	apply("remove", remove)
	if _, err = l.PrepareBatch("again", "Remove unknown exception", repo, parent, []any{remove}); err == nil {
		t.Fatal("removed unknown exception")
	}
	apply("user", value.Merge(op, value.Map{"scope": "user"}))
	root, _ := l.Locations.Path("policies")
	file := filepath.Join(root, "user", "ci-exceptions.json")
	user, err := storage.Read(file)
	if err != nil || user["identity"] != "user" {
		t.Fatal(user, err)
	}
	entry := value.Obj(value.List(user["entries"])[0])
	entry["workflow"] = ".github/workflows/other.yml"
	if err = storage.Write(file, user); err != nil {
		t.Fatal(err)
	}
	if _, err = l.DomainSnapshot([]string{"ci-exceptions"}, repo, parent); err == nil {
		t.Fatal("accepted changed exception")
	}
}

func TestCIExceptionValidation(t *testing.T) {
	t.Parallel()
	fields := value.Map{"kind": "test", "workflow": ".github/workflows/test.yml", "job": "test", "test": "TestA", "signature": nil, "reason": "Recorded decision"}
	if _, err := exceptionEntry(fields); err != nil {
		t.Fatal(err)
	}
	for _, change := range []value.Map{{"workflow": ".github/workflows/../test.yml"}, {"kind": "pipeline"}, {"job": nil}, {"test": " "}, {"reason": nil}, {"id": "other"}, {"signature": false}} {
		if _, err := exceptionEntry(value.Merge(fields, change)); err == nil {
			t.Fatal(change)
		}
	}
}

func TestCIExceptionPrecedence(t *testing.T) {
	t.Parallel()
	l := loader(t)
	const repo = "github.com/o/r"
	original, err := l.CIExceptions(repo)
	if err != nil || original["configured"] != false {
		t.Fatal(original, err)
	}
	user, _ := l.domainPath("ci-exceptions", "")
	local, _ := l.domainPath("ci-exceptions", repo)
	entry, err := exceptionEntry(value.Map{"kind": "pipeline", "workflow": ".github/workflows/test.yml", "job": nil, "test": nil, "signature": nil, "reason": "Skip job"})
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.Write(user, value.Map{"schema_version": 1, "identity": "user", "entries": []any{entry}}); err != nil {
		t.Fatal(err)
	}
	inherited, err := l.CIExceptions(repo)
	if err != nil || inherited["source"] != "user" || len(value.List(inherited["entries"])) != 1 || original["fingerprint"] == inherited["fingerprint"] {
		t.Fatal(inherited, err)
	}
	if err := storage.Write(local, value.Map{"schema_version": 1, "identity": "remote:" + repo, "entries": []any{}}); err != nil {
		t.Fatal(err)
	}
	empty, err := l.CIExceptions(repo)
	if err != nil || empty["source"] != "repo" || len(value.List(empty["entries"])) != 0 || empty["fingerprint"] == inherited["fingerprint"] {
		t.Fatal(empty, err)
	}
	if err := storage.Atomic(local, []byte("damaged")); err != nil {
		t.Fatal(err)
	}
	if _, err := l.CIExceptions(repo); err == nil {
		t.Fatal("inherited user exception after repository damage")
	}
}
