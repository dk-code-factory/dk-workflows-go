// Package issues owns read-only issue drafting and separately authorized
// GitHub writes. PR workflows never grant issue publication authority.
package issues

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	workflows "github.com/dk-code-factory/dk-workflows-go"
	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const Skill = "dk-workflows:dk-issue"

type Controller struct {
	Loader                          config.Loader
	API                             github.API
	Repository, Upstream, Directory string
}

func (c Controller) root() string { return "repos/" + strings.SplitN(c.Repository, "/", 2)[1] }

func names(items any, field string) ([]string, error) {
	list := value.List(items)
	if list == nil {
		return nil, errors.New("expected issue metadata list")
	}
	result := []string{}
	seen := map[string]bool{}
	for _, v := range list {
		if field != "" {
			v = value.Obj(v)[field]
		}
		name := value.String(v)
		key := strings.ToLower(name)
		if !value.Text(name) || seen[key] || strings.ContainsAny(name, "\x00\r\n") {
			return nil, errors.New("invalid or ambiguous issue metadata")
		}
		seen[key] = true
		result = append(result, name)
	}
	slices.Sort(result)
	return result, nil
}

func (c Controller) get(ctx context.Context, n int) (value.Map, error) {
	raw, err := c.API.Call(ctx, "GET", fmt.Sprintf("%s/issues/%d", c.root(), n), nil)
	if err != nil {
		return nil, err
	}
	row := value.Obj(raw)
	if n < 1 || !value.Equal(row["number"], n) || value.Int(row["id"]) < 1 || row["pull_request"] != nil || !strings.EqualFold(value.String(row["html_url"]), fmt.Sprintf("https://%s/issues/%d", c.Repository, n)) || !value.Text(row["updated_at"]) || !value.Text(row["title"]) || value.Int(value.Obj(row["user"])["id"]) <= 0 {
		return nil, errors.New("expected exact GitHub issue identity and version")
	}
	out := value.Map{"id": row["id"], "number": n, "author": value.Obj(row["user"])["id"], "url": row["html_url"], "updated_at": row["updated_at"], "state": row["state"], "title": row["title"], "body": value.String(row["body"])}
	for k, f := range map[string]string{"labels": "name", "assignees": "login"} {
		values, err := names(row[k], f)
		if err != nil {
			return nil, err
		}
		out[k] = values
	}
	return out, nil
}

func (c Controller) Context(ctx context.Context, req, options value.Map) (value.Map, error) {
	subject, err := tasks.RepositoryIdentity(c.Repository)
	if err != nil || subject["repository"] != c.Repository || c.API == nil {
		return nil, errors.New("canonical issue repository and GitHub access required")
	}
	for k := range req {
		if k != "number" && k != "labels" && k != "assignees" {
			return nil, errors.New("unsupported issue selector")
		}
	}
	settings, err := c.Loader.Effective(Skill, c.Repository, c.Upstream, options)
	if err != nil {
		return nil, err
	}
	behavior, err := c.Loader.Behavior(Skill, "default", c.Repository, c.Upstream, nil, options)
	if err != nil {
		return nil, err
	}
	guidance, err := c.Loader.TaskGuidance(ctx, c.Directory, c.Repository)
	if err != nil {
		return nil, err
	}
	source, err := gitstate.IssueTemplate(ctx, c.Directory, value.String(settings.Options["template"]))
	if err != nil {
		return nil, err
	}
	var current value.Map
	if v, ok := req["number"]; ok {
		n := value.Int(v)
		if n < 1 || !value.Equal(v, n) {
			return nil, errors.New("positive issue number required")
		}
		current, err = c.get(ctx, n)
		if err != nil {
			return nil, err
		}
		if current["state"] != "open" {
			return nil, errors.New("open issue required for editing")
		}
	}
	metadata := value.Map{}
	for _, key := range []string{"labels", "assignees"} {
		desired, explicit := req[key]
		if !explicit {
			desired = settings.Options[key]
			if current != nil && len(value.List(desired)) == 0 {
				continue
			}
		}
		selected, err := names(desired, "")
		if err != nil {
			return nil, err
		}
		if len(selected) > 0 {
			rows, err := github.Pages(ctx, c.API, c.root()+"/"+key, "")
			if err != nil {
				return nil, err
			}
			field := "name"
			if key == "assignees" {
				field = "login"
			}
			available, err := names(rows, field)
			if err != nil {
				return nil, err
			}
			for _, name := range selected {
				if !slices.Contains(available, name) {
					return nil, fmt.Errorf("unverified issue %s", key)
				}
			}
		}
		if !explicit && current != nil {
			old, _ := current[key].([]string)
			selected = append(selected, old...)
			slices.Sort(selected)
			selected = slices.Compact(selected)
		}
		metadata[key] = selected
	}
	guide, err := workflows.Assets.ReadFile("upstream/runtime/dk-issue/references/field-schema.md")
	if err != nil {
		return nil, err
	}
	result := value.Map{"field_conventions": string(guide), "repository": c.Repository, "upstream": c.Upstream, "current": current, "source": source, "metadata": metadata, "fallback_sections": settings.Options["fallback_sections"], "guidance": guidance.Binding, "behavior": behavior.Fingerprint, "settings": value.MustDigest(settings.Options)}
	result["context"] = value.MustDigest(result)
	return result, nil
}

func ValidateFields(fields value.Map) error {
	title, body := value.String(fields["title"]), value.String(fields["body"])
	if len(fields) != 2 || !value.Text(title) || !value.Text(body) || strings.ContainsAny(title, "\r\n\x00") || strings.ContainsRune(body, 0) || strings.Contains(body, "<!--") || len(title) > 256 || len(body) > 65536 {
		return errors.New("review a nonempty plain issue title and body without template comments")
	}
	return nil
}
