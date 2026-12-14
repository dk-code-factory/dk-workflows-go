// Package github uses structured gh API calls; Go owns pagination and mutations.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type API interface {
	Call(context.Context, string, string, value.Map) (any, error)
}
type CLI struct{ Host, Directory string }

func (c CLI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	if c.Host == "" || strings.ContainsAny(c.Host, "/\x00\r\n") || strings.ContainsAny(path, "\x00\r\n") {
		return nil, errors.New("invalid GitHub host or API path")
	}
	args := []string{"api", "--hostname", c.Host, "--method", method, path, "-H", "Accept: application/vnd.github+json"}
	var input []byte
	var e error
	if body != nil {
		input, e = json.Marshal(body)
		if e != nil {
			return nil, e
		}
		args = append(args, "--input", "-")
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = c.Directory
	cmd.Stdin = bytes.NewReader(input)
	output, e := cmd.Output()
	if e != nil {
		return nil, fmt.Errorf("GitHub %s request failed; check native gh authentication and access: %w", method, e)
	}
	if len(bytes.TrimSpace(output)) == 0 {
		return nil, nil
	}
	return value.Decode(output)
}

type Pull struct {
	Host, Repository, URL, Title, Body, Head, Base, BaseTip, HeadRef, BaseRef, HeadRepository string
	Number, AuthorID                                                                          int
	State                                                                                     string
	Draft                                                                                     bool
	Merged                                                                                    bool
	lifecycleComplete                                                                         bool
}

func FetchPull(ctx context.Context, api API, repository, pr string) (Pull, error) {
	var p Pull
	subject, e := tasks.Identity(repository, pr)
	if e != nil {
		return p, e
	}
	parts := strings.Split(value.String(subject["repository"]), "/")
	u, _ := url.Parse(value.String(subject["pr"]))
	urlParts := strings.Split(u.Path, "/")
	number, _ := strconv.Atoi(urlParts[4])
	p.Host = parts[0]
	p.Repository = parts[1] + "/" + parts[2]
	p.URL = value.String(subject["pr"])
	p.Number = number
	raw, e := api.Call(ctx, "GET", fmt.Sprintf("repos/%s/pulls/%d", p.Repository, number), nil)
	if e != nil {
		return p, e
	}
	m := value.Obj(raw)
	if value.Int(m["number"]) != number || !strings.EqualFold(value.String(m["html_url"]), p.URL) {
		return p, errors.New("GitHub PR identity disagrees with requested subject")
	}
	p.Title = value.String(m["title"])
	p.Body = value.String(m["body"])
	p.AuthorID = value.Int(value.Obj(m["user"])["id"])
	p.State = value.String(m["state"])
	p.Draft = value.Bool(m["draft"])
	p.Merged = value.Bool(m["merged"])
	_, draftKnown := m["draft"].(bool)
	_, mergedKnown := m["merged"].(bool)
	p.lifecycleComplete = draftKnown && mergedKnown && (p.State == "open" || p.State == "closed")
	head := value.Obj(m["head"])
	base := value.Obj(m["base"])
	p.Head = value.String(head["sha"])
	p.Base = value.String(base["sha"])
	p.HeadRef = value.String(head["ref"])
	p.BaseRef = value.String(base["ref"])
	p.HeadRepository = value.String(value.Obj(head["repo"])["full_name"])
	if !strings.EqualFold(value.String(value.Obj(base["repo"])["full_name"]), p.Repository) || p.Head == "" || p.Base == "" || p.BaseRef == "" || p.AuthorID <= 0 {
		return p, errors.New("incomplete or conflicting PR repository identity")
	}
	branch, e := api.Call(ctx, "GET", "repos/"+p.Repository+"/git/ref/heads/"+url.PathEscape(p.BaseRef), nil)
	if e != nil {
		return p, e
	}
	p.BaseTip = value.String(value.Obj(value.Obj(branch)["object"])["sha"])
	if p.BaseTip == "" {
		return p, errors.New("live target branch tip unavailable")
	}
	return p, nil
}
func CurrentAccount(ctx context.Context, api API) (int, error) {
	m, e := api.Call(ctx, "GET", "user", nil)
	if e != nil {
		return 0, e
	}
	id := value.Int(value.Obj(m)["id"])
	if id <= 0 {
		return 0, errors.New("numeric current GitHub account identity unavailable")
	}
	return id, nil
}
func Pages(ctx context.Context, api API, path, field string) ([]any, error) {
	all := []any{}
	expected := -1
	for page := 1; page <= 10000; page++ {
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		raw, e := api.Call(ctx, "GET", fmt.Sprintf("%s%sper_page=100&page=%d", path, separator, page), nil)
		if e != nil {
			return nil, e
		}
		var list []any
		if field == "" {
			var ok bool
			list, ok = raw.([]any)
			if !ok {
				return nil, errors.New("paginated response must be a list")
			}
		} else {
			m := value.Obj(raw)
			var ok bool
			list, ok = m[field].([]any)
			if !ok {
				return nil, errors.New("missing paginated response field")
			}
			if count, ok := m["total_count"]; ok {
				n := value.Int(count)
				if expected >= 0 && n != expected {
					return nil, errors.New("GitHub listing changed during pagination")
				}
				expected = n
			}
		}
		all = append(all, list...)
		if len(list) < 100 {
			if expected >= 0 && len(all) != expected {
				return nil, errors.New("incomplete GitHub listing")
			}
			return all, nil
		}
	}
	return nil, errors.New("GitHub listing exceeds supported pagination bound")
}
func Conversation(ctx context.Context, api API, p Pull) (value.Map, error) {
	base := "repos/" + p.Repository
	comments, e := Pages(ctx, api, fmt.Sprintf("%s/issues/%d/comments", base, p.Number), "")
	if e != nil {
		return nil, e
	}
	reviews, e := Pages(ctx, api, fmt.Sprintf("%s/pulls/%d/reviews", base, p.Number), "")
	if e != nil {
		return nil, e
	}
	inline, e := Pages(ctx, api, fmt.Sprintf("%s/pulls/%d/comments", base, p.Number), "")
	if e != nil {
		return nil, e
	}
	return value.Map{"comments": comments, "reviews": reviews, "inline_comments": inline}, nil
}
