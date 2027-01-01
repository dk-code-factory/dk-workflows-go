package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type improvementAPI struct {
	row   value.Map
	sends int
}

func (a *improvementAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	user := value.Map{"login": "worker", "id": 11}
	repo := strings.TrimPrefix(clients.Prefix+"golang", "github.com/")
	root := "repos/" + repo
	switch {
	case path == "user":
		return user, nil
	case path == root:
		return value.Map{"id": 100, "full_name": repo, "has_issues": true, "archived": false, "permissions": value.Map{"push": true}}, nil
	case strings.HasPrefix(path, root+"/issues?"):
		if a.row != nil {
			return []any{a.row}, nil
		}
		return []any{}, nil
	case strings.HasPrefix(path, root+"/branches?"):
		return []any{}, nil
	case path == root+"/issues/8":
		return a.row, nil
	case method == "POST" && path == root+"/issues":
		a.sends++
		a.row = value.Map{"id": 200, "number": 8, "state": "open", "title": body["title"], "body": body["body"], "labels": []any{}, "assignees": []any{}, "user": user, "html_url": "https://github.com/" + repo + "/issues/8", "updated_at": "2026-12-01T00:00:00Z"}
		return a.row, nil
	default:
		return nil, errors.New("unexpected request " + path)
	}
}

func TestImprovementPublication(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := crashFixture{root: root, loc: storage.Locations{Home: root + "/private"}}
	s := f.server(t)
	dir := t.TempDir()
	git := func(args ...string) string {
		raw, err := tasks.Git(t.Context(), dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	git("init", "-q")
	git("-c", "commit.gpgsign=false", "-c", "user.name=fixture", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-m", "base")
	api := &improvementAPI{}
	candidate := value.Map{"revision": git("rev-parse", "HEAD"), "recommendation": "Investigate regression coverage."}
	load := func(profile, mode string) servicepolicy.Gate {
		if err := os.WriteFile(root+"/policy", []byte(`{"version":1,"repositories":{"scylladb/alternator-client-golang":{"profile":"`+profile+`","improvements":{"compression":"`+mode+`"}}}}`), 0600); err != nil {
			t.Fatal(err)
		}
		gate, err := s.Policy.Admit(clients.Prefix+"golang", dir)
		if err != nil {
			t.Fatal(err)
		}
		return gate
	}
	denied := load("developer", "issue")
	if _, err = s.publishImprovement(denied.Bind(t.Context()), denied, api, dir, candidate, "compression", "issue"); err == nil || api.sends != 0 {
		t.Fatal("backlog permission bypass")
	}
	g := load("autonomous", "issue")
	for range 2 {
		receipt, err := s.publishImprovement(g.Bind(t.Context()), g, api, dir, candidate, "compression", "issue")
		if err != nil || receipt["status"] != "verified" || api.sends != 1 {
			t.Fatal(receipt, err, api.sends)
		}
	}
	title := value.String(api.row["title"])
	if g.ImprovementAllowed(title) {
		t.Fatal("issue only allowed implementation")
	}
	if !load("autonomous", "implement").ImprovementAllowed(title) {
		t.Fatal("explicit implementation withheld")
	}
	if g.ImprovementAllowed(title) {
		t.Fatal("revoked policy")
	}
}
