package issues

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type issueAPI struct {
	row                   value.Map
	sends                 int
	lose, deny, ambiguous bool
}

func (a *issueAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	user := value.Map{"id": 1, "login": "owner"}
	if method == "GET" {
		switch path {
		case "user":
			return user, nil
		case "repos/o/r":
			return value.Map{"id": 43, "full_name": "o/r", "archived": false, "has_issues": true, "permissions": value.Map{"push": !a.deny}}, nil
		case "repos/o/r/issues/7":
			return a.row, nil
		case "repos/o/r/issues?state=all&creator=owner&per_page=100&page=1":
			if a.row == nil {
				return []any{}, nil
			}
			if a.ambiguous {
				return []any{a.row, value.Merge(a.row, value.Map{"number": 8})}, nil
			}
			return []any{a.row}, nil
		case "repos/o/r/labels?per_page=100&page=1":
			return []any{value.Map{"name": "bug"}}, nil
		case "repos/o/r/assignees?per_page=100&page=1":
			return []any{user}, nil
		}
	}
	if method == "POST" && path == "repos/o/r/issues" || method == "PATCH" && path == "repos/o/r/issues/7" {
		a.sends++
		if a.row == nil {
			a.row = value.Map{"id": 33, "number": 7, "user": user, "html_url": "https://github.com/o/r/issues/7", "state": "open", "labels": []any{}, "assignees": []any{}}
		}
		a.row["title"], a.row["body"], a.row["updated_at"] = body["title"], body["body"], "2026-12-12T09:04:00Z"
		for k, f := range map[string]string{"labels": "name", "assignees": "login"} {
			if list := value.List(body[k]); list != nil {
				rows := []any{}
				for _, name := range list {
					rows = append(rows, value.Map{f: name})
				}
				a.row[k] = rows
			}
		}
		if a.lose {
			return nil, errors.New("lost response")
		}
		return value.Clone(a.row), nil
	}
	return nil, fmt.Errorf("unexpected call %s %s", method, path)
}

func issueFixture(t *testing.T) (Controller, *issueAPI) {
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--no-gpg-sign", "--allow-empty", "-qm", "base"}} {
		if _, err := tasks.Git(t.Context(), dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	api := &issueAPI{}
	return Controller{Loader: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}, Repository: "github.com/o/r", Directory: dir, API: api}, api
}

func prepareIssue(t *testing.T, c Controller, selector, options value.Map) (string, value.Map) {
	t.Helper()
	ctx := t.Context()
	draft, err := c.Context(ctx, selector, options)
	if err != nil {
		t.Fatal(err)
	}
	input := value.Map{"issue": selector, "context": draft["context"], "fields": value.Map{"title": "Fix update delay", "body": "## Problem\nItems take a minute to appear.\n## Expected behavior\nRead the new item immediately."}}
	op, err := c.Prepare(ctx, input, options)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.Prepare(ctx, input, options)
	if err != nil || op["operation"] != again["operation"] {
		t.Fatal(again, err)
	}
	return value.String(op["operation"]), value.Map{"action": value.Obj(op["request"])["kind"], "request_hash": op["request_hash"], "approved": true, "source": "owner instruction"}
}

func TestIssueCreateReconciliation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ok", "lost", "ambiguous", "withdrawn", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			c, api := issueFixture(t)
			ctx := t.Context()
			path, approval := prepareIssue(t, c, value.Map{"labels": []any{"bug"}}, value.Map{"labels": []any{"unknown"}, "assignees": []any{"owner"}})
			for _, bad := range []value.Map{nil, value.Merge(approval, value.Map{"action": "edit-pr"}), value.Merge(approval, value.Map{"request_hash": "wrong"}), value.Merge(approval, value.Map{"source": ""})} {
				if _, err := c.Execute(ctx, path, bad, false); err == nil || api.sends != 0 {
					t.Fatal("unapproved", err)
				}
			}
			api.lose = mode == "lost" || mode == "ambiguous"
			api.deny = mode == "withdrawn"
			if mode == "duplicate" {
				api.row = value.Map{"number": 8, "title": "Fix update delay", "body": "## Problem\nItems take a minute to appear.\n## Expected behavior\nRead the new item immediately.", "user": value.Map{"id": 1}}
			}
			_, err := c.Execute(ctx, path, approval, false)
			if api.deny || mode == "duplicate" {
				if err == nil || api.sends != 0 {
					t.Fatal(err, api.sends)
				}
				return
			}
			if (err != nil) != api.lose {
				t.Fatal(err)
			}
			api.ambiguous = mode == "ambiguous"
			for _, readOnly := range []bool{true, false} {
				receipt, err := c.Execute(ctx, path, approval, readOnly)
				if api.sends != 1 || (err != nil) != api.ambiguous || err == nil && receipt["status"] != "verified" {
					t.Fatal(receipt, err, api.sends)
				}
			}
			if value.Obj(value.List(api.row["labels"])[0])["name"] != "bug" || value.Obj(value.List(api.row["assignees"])[0])["login"] != "owner" {
				t.Fatal(api.row)
			}
		})
	}
}

func TestIssueUpdateAndVersion(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ok", "changed", "wrong number", "pull", "unknown", "closed", "lost"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			c, api := issueFixture(t)
			ctx := t.Context()
			api.row = value.Map{"id": 33, "number": 7, "user": value.Map{"id": 9}, "html_url": "https://github.com/o/r/issues/7", "state": "open", "title": "Old", "body": "Original", "labels": []any{value.Map{"name": "prior"}}, "assignees": []any{value.Map{"login": "owner"}}, "updated_at": "2026-12-01T00:00:00Z"}
			selector := value.Map{"number": 7, "assignees": []any{}}
			switch mode {
			case "pull":
				api.row["pull_request"] = value.Map{}
			case "wrong number":
				api.row["number"] = 10
			case "closed":
				api.row["state"] = "closed"
			case "unknown":
				selector["labels"] = []any{"missing"}
			}
			if mode != "ok" && mode != "lost" && mode != "changed" {
				if _, err := c.Context(ctx, selector, nil); err == nil {
					t.Fatal("accepted invalid issue")
				}
				return
			}
			path, approval := prepareIssue(t, c, selector, value.Map{"labels": []any{"bug"}})
			if mode == "changed" {
				api.row["updated_at"] = "2026-12-02T00:00:00Z"
			}
			api.lose = mode == "lost"
			_, err := c.Execute(ctx, path, approval, false)
			if mode == "changed" {
				if err == nil || api.sends != 0 {
					t.Fatal(err)
				}
				return
			}
			if api.lose && err != nil {
				_, err = c.Execute(ctx, path, nil, true)
			}
			if err != nil || api.sends != 1 || len(value.List(api.row["assignees"])) != 0 || len(value.List(api.row["labels"])) != 2 || !strings.Contains(value.String(api.row["title"]), "delay") {
				t.Fatal(err, api.row)
			}
		})
	}
}

func TestIssueTemplateAndFieldGuidance(t *testing.T) {
	t.Parallel()
	c, api := issueFixture(t)
	ctx := t.Context()
	template := "ISSUE_TEMPLATE.md"
	commit := func(body string) {
		t.Helper()
		if err := storage.Atomic(filepath.Join(c.Directory, template), []byte(body)); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"add", template}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--no-gpg-sign", "-qm", "template"}} {
			if _, err := tasks.Git(ctx, c.Directory, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	commit("## Trigger\n## Impact")
	options := value.Map{"fallback_sections": []any{"Problem", "Goal"}, "labels": []any{"bug"}, "assignees": []any{"owner"}}
	selector := value.Map{"labels": []any{}, "assignees": []any{}}
	draft, err := c.Context(ctx, selector, options)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(value.String(draft["field_conventions"]), "Expected outcome") || value.Obj(value.Obj(draft["source"])["template"])["body"] != "## Trigger\n## Impact" || !value.Equal(draft["fallback_sections"], options["fallback_sections"]) || !value.Equal(draft["metadata"], selector) {
		t.Fatal(draft)
	}
	path, approval := prepareIssue(t, c, selector, options)
	commit("## Updated template")
	if _, err := c.Execute(ctx, path, approval, false); err == nil || api.sends != 0 {
		t.Fatal("dispatched stale issue", err, api.sends)
	}
}
