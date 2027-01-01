package releases

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/clients"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type fixture struct {
	language, head                        string
	sends                                 int
	published, expired, unprotected, lose bool
}

func (f *fixture) Call(_ context.Context, method, path string, body value.Map) (any, error) {
	repo := strings.TrimPrefix(clients.Prefix+f.language, "github.com/")
	route := strings.TrimPrefix(path, "repos/"+repo+"/")
	a := adapters[f.language]
	switch {
	case route == "user":
		return value.Map{"id": 12}, nil
	case strings.HasPrefix(route, "tags?"):
		tags := []any{value.Map{"name": "v1.0.0"}}
		if f.published {
			tags = append(tags, value.Map{"name": "v1.0.1"})
		}
		return tags, nil
	case strings.HasPrefix(route, "releases?"):
		return []any{}, nil
	case route == "git/ref/heads/main":
		return value.Map{"object": value.Map{"sha": f.head}}, nil
	case strings.HasPrefix(route, "contents/.github/workflows/"):
		blob := a.Publish
		if strings.Contains(route, "dry-run") {
			blob = a.Preview
		}
		return value.Map{"type": "file", "sha": blob}, nil
	case route == "environments/release":
		rules := []any{value.Map{"type": "required_reviewers"}}
		if f.unprotected {
			rules = []any{}
		}
		return value.Map{"name": "release", "id": 78, "protection_rules": rules}, nil
	case route == "actions/runs/1/artifacts?per_page=100":
		name := a.Artifact
		if strings.HasSuffix(name, "-") {
			name += "1"
		}
		return value.Map{"total_count": 1, "artifacts": []any{value.Map{"name": name, "id": 15, "expired": f.expired, "digest": "sha256:" + strings.Repeat("d", 64), "size_in_bytes": 125}}}, nil
	case route == "actions/runs/1" || route == "actions/runs/2":
		id, file := 1, "release-dry-run.yml"
		if strings.HasSuffix(route, "2") {
			id, file = 2, "release.yml"
		}
		return value.Map{"id": id, "run_attempt": 1, "actor": value.Map{"id": 12}, "repository": value.Map{"full_name": repo}, "event": "workflow_dispatch", "head_branch": "main", "head_sha": f.head, "path": ".github/workflows/" + file, "status": "completed", "conclusion": "success"}, nil
	case method == "POST" && strings.HasSuffix(route, "/dispatches"):
		file := "release-dry-run.yml"
		if f.sends == 1 {
			file = "release.yml"
		}
		if route != "actions/workflows/"+file+"/dispatches" || !value.Equal(body, value.Map{"ref": "main", "inputs": value.Map{"release-version": "v1.0.1"}}) {
			return nil, errors.New("wrong dispatch")
		}
		f.sends++
		if f.lose {
			return nil, errors.New("lost response")
		}
		return value.Map{"workflow_run_id": f.sends}, nil
	}
	return nil, fmt.Errorf("unexpected %s %s", method, path)
}
func setup(t *testing.T, language string) (Controller, *fixture, Request) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := root + "/policy"
	if err = os.WriteFile(file, []byte(`{"version":1,"repositories":{"scylladb/alternator-client-*":{"profile":"developer","permissions":{"release_preview":true},"releases":{"mode":"explicit"}}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	r := Request{Repository: clients.Prefix + language, Action: "plan", Notes: "Fix node discovery", Changelog: "Refresh on timeout", Compatibility: "No API change", Source: "operator ticket"}
	g, err := (servicepolicy.Source{Path: file}).Admit(r.Repository, "")
	if err != nil {
		t.Fatal(err)
	}
	j, err := publication.New(storage.Locations{Home: t.TempDir()}, "")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{language: language, head: strings.Repeat("a", 40)}
	return Controller{API: f, Gate: g, Journal: j}, f, r
}

func TestVersionedAdapters(t *testing.T) {
	t.Parallel()
	for lang := range adapters {
		t.Run(lang, func(t *testing.T) {
			c, f, r := setup(t, lang)
			ctx := t.Context()
			m, err := c.Execute(ctx, r)
			if err != nil || m["publication_blocked"] != true {
				t.Fatal(m, err)
			}
			r.Version = value.String(value.Obj(m["plan"])["version"])
			r.Action = "preview"
			r.Approval = value.String(m["preview_approval"])
			for range 2 {
				if _, err = c.Execute(ctx, r); err != nil || f.sends != 1 {
					t.Fatal(f.sends, err)
				}
			}
			r.Action = "plan"
			m, err = c.Execute(ctx, r)
			if err != nil || !value.Text(m["publication_approval"]) {
				t.Fatal(m, err)
			}
			r.Action = "publish"
			r.Approval = value.String(m["publication_approval"])
			f.expired = true
			if _, err = c.Execute(ctx, r); err == nil {
				t.Fatal("expired artifact accepted")
			}
			f.expired = false
			f.unprotected = true
			if _, err = c.Execute(ctx, r); err == nil {
				t.Fatal("unprotected environment accepted")
			}
			f.unprotected = false
			f.published = true
			if _, err = c.Execute(ctx, r); err == nil {
				t.Fatal("existing version accepted")
			}
			f.published = false
			original := f.head
			f.head = strings.Repeat("b", 40)
			if _, err = c.Execute(ctx, r); err == nil {
				t.Fatal("changed head accepted")
			}
			f.head = original
			for range 2 {
				if _, err = c.Execute(ctx, r); err != nil || f.sends != 2 {
					t.Fatal(f.sends, err)
				}
			}
			r.Action = "status"
			if result, err := c.Execute(ctx, r); err != nil || value.Obj(result["publish"])["state"] != "completed" {
				t.Fatal(result, err)
			}
		})
	}
}
func TestReleaseDispatchLostResponse(t *testing.T) {
	t.Parallel()
	c, f, r := setup(t, "java")
	plan, err := c.Execute(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	f.lose = true
	r.Action, r.Version, r.Approval = "preview", "v1.0.1", value.String(plan["preview_approval"])
	for range 2 {
		if _, err = c.Execute(t.Context(), r); err == nil || f.sends != 1 {
			t.Fatal("uncertain dispatch replayed", err, f.sends)
		}
	}
}
func TestStableSelection(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"v2.00.0", "v2.0.0-rc.1", "1.0.1", "v1.0.0", "v0.9.9", "v1.0.1+candidate"} {
		if _, _, err := selectVersion(bad, []string{"v1.0.0"}); err == nil {
			t.Fatal(bad)
		}
	}
	if next, _, err := selectVersion("", []string{"v1.2.99", "v1.10.9"}); err != nil || next != "v1.10.10" {
		t.Fatal(next, err)
	}
}

func TestPinnedDispatchWorkflows(t *testing.T) {
	t.Parallel()
	root := os.Getenv("DK_CLIENT_FIXTURES")
	if root == "" {
		t.Skip("set DK_CLIENT_FIXTURES to pinned clients")
	}
	for lang, a := range adapters {
		for file, want := range map[string]string{"release-dry-run.yml": a.Preview, "release.yml": a.Publish} {
			out, err := tasks.Git(t.Context(), filepath.Join(root, lang), "rev-parse", "HEAD:.github/workflows/"+file)
			if err != nil || strings.TrimSpace(string(out)) != want {
				t.Fatalf("%s %s: %s %v", lang, file, out, err)
			}
		}
	}
}
