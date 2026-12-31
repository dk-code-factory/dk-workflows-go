package issues

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (c Controller) identity(ctx context.Context) (value.Map, error) {
	raw, err := c.API.Call(ctx, "GET", "user", nil)
	if err != nil {
		return nil, err
	}
	user := value.Obj(raw)
	raw, err = c.API.Call(ctx, "GET", c.root(), nil)
	if err != nil {
		return nil, err
	}
	repo := value.Obj(raw)
	perms := value.Obj(repo["permissions"])
	if value.Int(user["id"]) <= 0 || !value.Text(user["login"]) || value.Int(repo["id"]) <= 0 || !strings.EqualFold(value.String(repo["full_name"]), strings.TrimPrefix(c.root(), "repos/")) || repo["has_issues"] != true || repo["archived"] != false || perms["push"] != true && perms["triage"] != true && perms["admin"] != true {
		return nil, errors.New("exact actor and issue management access required")
	}
	return value.Map{"actor": user["id"], "login": user["login"], "repo_id": repo["id"]}, nil
}

func (c Controller) Prepare(ctx context.Context, input, options value.Map) (value.Map, error) {
	selector, fields := value.Obj(input["issue"]), value.Obj(input["fields"])
	if len(input) != 3 || selector == nil || !value.Text(input["context"]) {
		return nil, errors.New("expected issue selector, draft context and reviewed fields")
	}
	if err := ValidateFields(fields); err != nil {
		return nil, err
	}
	current, err := c.Context(ctx, selector, options)
	if err != nil {
		return nil, err
	}
	if input["context"] != current["context"] {
		return nil, errors.New("issue inputs changed, refresh the draft")
	}
	identity, err := c.identity(ctx)
	if err != nil {
		return nil, err
	}
	kind := "create-issue"
	if selector["number"] != nil {
		kind = "update-issue"
	}
	expected := value.Map{"context": current["context"], "identity": identity, "original": current["current"]}
	approved := value.Map{"issue": selector, "options": options, "fields": value.Merge(fields, value.Obj(current["metadata"]))}
	approved["publication_authority"] = value.Map{"skill": Skill, "draft": value.MustDigest([]any{kind, c.Repository, expected, approved})}
	journal, err := publication.New(c.Loader.Locations, c.Directory)
	if err != nil {
		return nil, err
	}
	return journal.Prepare(ctx, kind, c.Repository, expected, approved)
}

type publisher struct {
	Controller
	digest   string
	approval value.Map
}

func (c Controller) Execute(ctx context.Context, path string, approval value.Map, reconcile bool) (value.Map, error) {
	j, err := publication.New(c.Loader.Locations, c.Directory)
	if err != nil {
		return nil, err
	}
	op, err := j.Load(path)
	if err != nil {
		return nil, err
	}
	req := value.Obj(op["request"])
	a := value.Obj(req["approved"])
	auth := value.Obj(a["publication_authority"])
	if c.Repository == "" || !strings.Contains(c.Repository, "/") || req["target"] != c.Repository || auth["skill"] != Skill || req["kind"] != "create-issue" && req["kind"] != "update-issue" {
		return nil, errors.New("not an issue operation for this repository")
	}
	if !reconcile && (len(approval) != 4 || approval["action"] != req["kind"] || approval["request_hash"] != op["request_hash"] || approval["approved"] != true || !value.Text(approval["source"])) {
		return nil, errors.New("explicit sourced approval of this exact issue change required")
	}
	return j.Execute(ctx, path, publisher{c, value.String(op["request_hash"]), approval}, reconcile)
}

func (p publisher) matching(ctx context.Context, actor, fields value.Map) (int, error) {
	rows, err := github.Pages(ctx, p.API, p.root()+"/issues?state=all&creator="+url.QueryEscape(value.String(actor["login"])), "")
	if err != nil {
		return 0, err
	}
	found := 0
	for _, raw := range rows {
		row := value.Obj(raw)
		if row["pull_request"] != nil {
			continue
		}
		if !value.Text(row["title"]) || value.Int(row["number"]) <= 0 || !value.Equal(value.Obj(row["user"])["id"], actor["actor"]) {
			return 0, errors.New("incomplete issue inventory")
		}
		if row["title"] == fields["title"] && row["body"] == fields["body"] {
			if found != 0 {
				return 0, errors.New("ambiguous issue creation")
			}
			found = value.Int(row["number"])
		}
	}
	return found, nil
}

func (p publisher) Check(ctx context.Context, op value.Map, after bool) error {
	req := value.Obj(op["request"])
	if op["request_hash"] != p.digest || value.MustDigest(req) != p.digest {
		return errors.New("issue intent changed")
	}
	expected, a := value.Obj(req["expected"]), value.Obj(req["approved"])
	actor, err := p.identity(ctx)
	if err != nil || !value.Equal(actor, expected["identity"]) {
		return errors.Join(err, errors.New("issue publisher changed"))
	}
	if after {
		return nil
	}
	selector := value.Obj(a["issue"])
	fields := value.Obj(a["fields"])
	if req["kind"] == "create-issue" {
		n, err := p.matching(ctx, actor, fields)
		if err != nil || n != 0 {
			return errors.Join(err, errors.New("cannot exclude an existing identical issue"))
		}
	}
	current, err := p.Context(ctx, selector, value.Obj(a["options"]))
	if err != nil {
		return err
	}
	text := value.Map{"title": fields["title"], "body": fields["body"]}
	if ValidateFields(text) != nil || !value.Equal(fields, value.Merge(text, value.Obj(current["metadata"]))) || current["context"] != expected["context"] || !value.Equal(current["current"], expected["original"]) || (req["kind"] == "create-issue") != (selector["number"] == nil) {
		return errors.New("issue content, metadata or policy changed")
	}
	// The journal persists this with the send intent, before dispatch.
	op["issue_approval"] = value.Clone(p.approval)
	return nil
}

func (p publisher) Send(ctx context.Context, op value.Map) (any, error) {
	req := value.Obj(op["request"])
	a := value.Obj(req["approved"])
	method, path := "POST", p.root()+"/issues"
	if req["kind"] == "update-issue" {
		method, path = "PATCH", fmt.Sprintf("%s/%d", path, value.Int(value.Obj(a["issue"])["number"]))
	}
	return p.API.Call(ctx, method, path, value.Obj(a["fields"]))
}

func (p publisher) Observe(ctx context.Context, op value.Map) (any, error) {
	proof := value.Obj(op["issue_approval"])
	if proof["request_hash"] != p.digest || proof["approved"] != true || proof["action"] != value.Obj(op["request"])["kind"] || !value.Text(proof["source"]) {
		return nil, errors.New("original issue approval missing")
	}
	if op["request_hash"] != p.digest {
		return nil, errors.New("issue operation changed")
	}
	req := value.Obj(op["request"])
	expected, a := value.Obj(req["expected"]), value.Obj(req["approved"])
	actor := value.Obj(expected["identity"])
	fields := value.Obj(a["fields"])
	original := value.Obj(expected["original"])
	n := value.Int(original["number"])
	if req["kind"] == "create-issue" {
		n = value.Int(value.Obj(op["response"])["number"])
		if n == 0 {
			var err error
			n, err = p.matching(ctx, actor, fields)
			if err != nil || n == 0 {
				return nil, errors.Join(err, errors.New("created issue not uniquely established"))
			}
		}
	}
	row, err := p.get(ctx, n)
	if err != nil {
		return nil, err
	}
	if row["state"] != "open" || req["kind"] == "create-issue" && !value.Equal(row["author"], actor["actor"]) || req["kind"] == "update-issue" && (!value.Equal(original["id"], row["id"]) || !value.Equal(original["author"], row["author"])) {
		return nil, errors.New("issue identity changed")
	}
	for _, ref := range []value.Map{value.Obj(op["response"]), value.Obj(op["receipt"])} {
		if ref != nil && (!value.Equal(ref["id"], row["id"]) || !value.Equal(ref["number"], n)) {
			return nil, errors.New("issue response identity changed")
		}
	}
	for _, key := range []string{"title", "body", "labels", "assignees"} {
		want, ok := fields[key]
		if !ok {
			want = original[key]
		}
		if !value.Equal(row[key], want) {
			return nil, errors.New("issue readback differs from approved " + key)
		}
	}
	return value.Map{"id": row["id"], "url": row["url"], "number": n, "updated_at": row["updated_at"], "fields_digest": value.MustDigest(fields)}, nil
}
