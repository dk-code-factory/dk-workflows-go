package publication

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ExplicitAccess resolves the current actor and action-specific native
// evidence needed by a standalone controller. It never publishes anything.
func (p GitHubPublisher) ExplicitAccess(ctx context.Context, request value.Map, merged bool) (value.Map, error) {
	pr := value.String(request["pr"])
	root, n, err := endpoint(pr)
	if err != nil {
		return nil, err
	}
	actor, err := p.actor(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := p.API.Call(ctx, "GET", root, nil)
	if err != nil {
		return nil, err
	}
	repo := value.Obj(raw)
	permissions := value.Obj(repo["permissions"])
	kind := value.String(request["kind"])
	if permissions["pull"] != true {
		return nil, errors.New("current repository read permission is unavailable or denied")
	}
	if (kind == "request-review" || kind == "merge-pr" || kind == "create-draft-pr") && permissions["push"] != true {
		return nil, errors.New("current repository write permission is unavailable or denied")
	}
	raw, err = p.API.Call(ctx, "GET", root+"/pulls/"+n, nil)
	if err != nil {
		return nil, err
	}
	pull := value.Obj(raw)
	author := value.Obj(pull["user"])
	if !strings.EqualFold(value.String(pull["html_url"]), pr) || !positive(author["id"]) || pull["state"] != "open" && !merged {
		return nil, errors.New("current publication PR and author identity unavailable")
	}
	proof := value.Map{"actor": actor["id"], "author": author["id"]}
	switch kind {
	case "create-draft-pr":
		if !value.Equal(actor["id"], author["id"]) {
			return nil, errors.New("draft creation requires owned source PR")
		}
	case "edit-pr":
		if permissions["push"] != true && !value.Equal(actor["id"], author["id"]) {
			return nil, errors.New("current PR metadata edit permission is unavailable or denied")
		}
	case "resolve-thread", "reply-inline":
		if !positive(request["parent"]) {
			return nil, errors.New("positive inline parent ID required")
		}
		parent := value.Int(request["parent"])
		raw, err := p.API.Call(ctx, "GET", root+"/pulls/comments/"+strconv.Itoa(parent), nil)
		if err != nil {
			return nil, err
		}
		item := value.Obj(raw)
		if !value.Equal(item["id"], parent) || item["in_reply_to_id"] != nil ||
			!strings.HasSuffix(strings.ToLower(value.String(item["pull_request_url"])), "/"+root+"/pulls/"+n) || !value.Text(item["path"]) || !value.Text(item["updated_at"]) {
			return nil, errors.New("current inline root is missing or does not belong to this PR")
		}
		proof["path"] = item["path"]
		proof["root"] = value.MustDigest(projection(item, "id", "body", "updated_at", "path", "original_commit_id"))
	case "request-review":
		proof["recipients"], err = p.recipientIdentities(ctx, request, root, author["id"])
		if err != nil {
			return nil, err
		}
	}
	return proof, nil
}

func (p GitHubPublisher) recipientIdentities(ctx context.Context, request value.Map, root string, author any) (value.Map, error) {
	users, teams := value.Map{}, value.Map{}
	for _, raw := range value.List(request["reviewers"]) {
		name := value.String(raw)
		if !login.MatchString(name) || users[strings.ToLower(name)] != nil {
			return nil, errors.New("reviewers require distinct native logins")
		}
		result, err := p.API.Call(ctx, "GET", root+"/collaborators/"+name+"/permission", nil)
		if err != nil {
			return nil, fmt.Errorf("review recipient %q: %w", name, err)
		}
		info := value.Obj(result)
		user := value.Obj(info["user"])
		if !strings.EqualFold(value.String(user["login"]), name) || !positive(user["id"]) || value.Equal(user["id"], author) || !repositoryReadRole(info["permission"]) {
			return nil, fmt.Errorf("review recipient %q lacks verified repository access or is the PR author", name)
		}
		users[strings.ToLower(name)] = user["id"]
	}
	owner, _, _ := strings.Cut(strings.TrimPrefix(root, "repos/"), "/")
	for _, raw := range value.List(request["team_reviewers"]) {
		name := value.String(raw)
		if !login.MatchString(name) || teams[strings.ToLower(name)] != nil {
			return nil, errors.New("review teams require distinct native slugs")
		}
		route := "orgs/" + owner + "/teams/" + name
		result, err := p.API.Call(ctx, "GET", route, nil)
		if err != nil {
			return nil, fmt.Errorf("review team %q: %w", name, err)
		}
		team := value.Obj(result)
		if !strings.EqualFold(value.String(team["slug"]), name) || !positive(team["id"]) {
			return nil, fmt.Errorf("review team %q identity is unavailable", name)
		}
		// The default representation is 204 on repository access and 404
		// when permission or visibility is missing.
		if _, err := p.API.Call(ctx, "GET", route+"/"+root, nil); err != nil {
			return nil, fmt.Errorf("review team %q repository access: %w", name, err)
		}
		teams[strings.ToLower(name)] = team["id"]
	}
	if len(users)+len(teams) == 0 {
		return nil, errors.New("review requests require verified recipients")
	}
	return value.Map{"users": users, "teams": teams}, nil
}

func repositoryReadRole(raw any) bool {
	switch raw {
	case "read", "triage", "write", "maintain", "admin":
		return true
	}
	return false
}
