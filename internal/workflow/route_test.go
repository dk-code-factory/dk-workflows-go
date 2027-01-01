package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestInspectOwnershipRoute(t *testing.T) {
	t.Parallel()
	loader := config.Loader{Locations: storage.Locations{Home: t.TempDir()}}
	const repository = "github.com/o/r"
	actor := value.Map{"id": 2, "login": "another"}
	pr := handlerPull(strings.Repeat("a", 40))
	author := value.Obj(pr["user"])
	author["login"] = "owner"
	r := Runtime{Repository: repository, PR: "https://github.com/O/R/pull/01", Engine: &Engine{Config: loader}, API: decisionAPI(func(_ context.Context, method, path string, body value.Map) (any, error) {
		if method != "GET" || body != nil {
			t.Fatal("unexpected mutation")
		}
		switch path {
		case "repos/o/r/pulls/1":
			return pr, nil
		case "user":
			return actor, nil
		}
		t.Fatal(path)
		return nil, nil
	})}
	check := func(options value.Map, ownership, process, skill string) {
		t.Helper()
		got, err := r.InspectRoute(t.Context(), options)
		if err != nil || got["pr"] != pr["html_url"] || got["ownership"] != ownership || got["process"] != process || got["skill"] != skill || value.Obj(got["invocation"])["skill"] != skill {
			t.Fatal(got, err)
		}
	}
	check(nil, "others", "pr-review", "dk-workflows:dk-pr-review")
	accounts := value.Map{"personal_accounts": []any{value.Map{"id": 1, "host": "GITHUB.COM"}}}
	check(accounts, "mine", "pr-fix", "dk-workflows:dk-pr-fix")
	check(value.Map{"personal_accounts": []any{value.Map{"id": 1, "host": "example.org"}}}, "others", "pr-review", "dk-workflows:dk-pr-review")
	actor["id"] = 1
	path, err := loader.ScopePath(repository)
	if err != nil {
		t.Fatal(err)
	}
	if err = storage.Write(path, value.Map{"processes": value.Map{"pr-iter": value.Map{"routes": value.Map{"own_pr": "custom"}}, "custom": value.Map{"coordinator": value.Map{"skill": "dk-workflows:dk-pr-fix", "options": value.Map{}}}}}); err != nil {
		t.Fatal(err)
	}
	check(nil, "mine", "custom", "dk-workflows:dk-pr-fix")
	check(value.Map{"routes": value.Map{"own_pr": value.Map{"skill": "dk-workflows:dk-pr-review", "options": value.Map{}, "required": true}}}, "mine", "pr-review", "dk-workflows:dk-pr-review")
	for _, a := range []value.Map{author, actor} {
		name := a["login"]
		delete(a, "login")
		if _, err = r.InspectRoute(t.Context(), nil); err == nil {
			t.Fatal("missing login accepted")
		}
		a["login"] = name
	}
	value.Obj(pr["head"])["sha"] = "unknown"
	if _, err = r.InspectRoute(t.Context(), nil); err == nil {
		t.Fatal("missing head accepted")
	}
}
