package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestDescriptionDraft(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	git := func(args ...string) string {
		b, err := tasks.Git(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q")
	commit := func(msg string) string {
		git("-c", "user.name=test", "-c", "user.email=test@example.org", "commit", "--no-gpg-sign", "--allow-empty", "-qm", msg)
		return git("rev-parse", "HEAD")
	}
	base, head := commit("base"), commit("head")
	pr := "https://github.com/o/r/pull/2"
	body := "## Issue\nOriginal\n## Decisions\n- settled\n## Release\nKeep"
	api := decisionAPI(func(_ context.Context, m, path string, _ value.Map) (any, error) {
		if m != "GET" {
			t.Fatal(m)
		}
		switch path {
		case "repos/o/r/pulls/2":
			repo := value.Map{"full_name": "o/r"}
			return value.Map{"html_url": pr, "number": 2, "title": "Title", "body": body, "state": "open", "draft": false, "merged": false, "user": value.Map{"id": 1}, "base": value.Map{"sha": base, "ref": "main", "repo": repo}, "head": value.Map{"sha": head, "ref": "feature", "repo": repo}}, nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": base}}, nil
		}
		return nil, fmt.Errorf("unexpected endpoint %s", path)
	})
	r := Runtime{Engine: &Engine{Config: config.Loader{Locations: storage.Locations{Home: t.TempDir()}}}, PR: pr, Repository: "github.com/o/r", Directory: dir, API: api}
	options := value.Map{"update_title": false}
	request, err := r.bindDescription(ctx, Request{Invocation: config.Invocation{Skill: descriptionSkill, Options: options}, Inputs: value.Map{"pr_description": value.Map{"fabricated": true}}})
	if err != nil {
		t.Fatal(err)
	}
	inputs := value.Obj(request.Inputs["pr_description"])
	if inputs["fabricated"] != nil || inputs["body"] != body || inputs["head"] != head {
		t.Fatal(inputs)
	}
	draft := strings.Replace(body, "Original", "Updated", 1)
	if err := request.Validate(value.Map{"fields": value.Map{"body": draft}}); err != nil {
		t.Fatal(err)
	}
	for _, fields := range []value.Map{{"title": "Wrong", "body": draft}, {"body": draft + " revised"}, {"body": strings.Replace(draft, "settled", "pending", 1)}, {"body": draft + "\n## Alternatives\nprivate"}} {
		if err := request.Validate(value.Map{"fields": fields}); err == nil {
			t.Fatal(fields)
		}
	}
	body += " edited remotely"
	fresh, err := r.descriptionInputs(ctx, options)
	if err != nil || fresh["context"] == inputs["context"] {
		t.Fatal(fresh, err)
	}
}

func TestStandaloneDescriptionScope(t *testing.T) {
	t.Parallel()
	req := Request{ID: "run", policyRoot: "run", Invocation: config.Invocation{Skill: descriptionSkill}}
	if !standaloneDescription(req) {
		t.Fatal("standalone skill not selected")
	}
	req.ID = "run/finalizers/1/work"
	if standaloneDescription(req) {
		t.Fatal("nested description reclassified as standalone")
	}
	req.policyRoot = ""
	if standaloneDescription(req) {
		t.Fatal("historical description reclassified as standalone")
	}
}
