package publication

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func draftBranch(name string) bool {
	if !value.Text(name) || name == "HEAD" || name == "@" || strings.HasPrefix(name, "refs/") || strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".") || strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.ContainsAny(name, "~^:?*[\\") {
		return false
	}
	for _, r := range name {
		if r <= 32 || r == 127 {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// draftCandidates includes closed PRs so reopening a historical PR never
// supplies a receipt for a new operation.
func (p GitHubPublisher) draftCandidates(ctx context.Context, a value.Map) ([]any, error) {
	root, _, err := endpoint(value.String(a["pr"]))
	if err != nil {
		return nil, err
	}
	owner, _, _ := strings.Cut(strings.TrimPrefix(root, "repos/"), "/")
	branch := value.String(a["head_branch"])
	if !draftBranch(branch) {
		return nil, errors.New("invalid draft branch")
	}
	return github.Pages(ctx, p.API, root+"/pulls?state=all&head="+url.QueryEscape(owner+":"+branch), "")
}

func (p GitHubPublisher) draftState(ctx context.Context, a, meta value.Map, before bool) ([]any, error) {
	root, _, err := endpoint(value.String(a["pr"]))
	if err != nil {
		return nil, err
	}
	head, base := value.String(a["head_branch"]), value.String(a["base_branch"])
	source := value.Obj(meta["lifecycle"])
	if !draftBranch(head) || !draftBranch(base) || head == base || head == source["head_ref"] ||
		!strings.EqualFold(value.String(source["head_repository"]), strings.TrimPrefix(root, "repos/")) ||
		!value.Text(a["title"]) || strings.ContainsAny(value.String(a["title"]), "\r\n") || !value.Text(a["body"]) ||
		!positive(a["actor_id"]) || a["publication_authority"] == nil || a["owner_policy"] != "dk-workflows:dk-pr-fix" {
		return nil, errors.New("owned same-repository source, separate branches and exact draft text required")
	}
	raw, err := p.API.Call(ctx, "GET", root, nil)
	if err != nil {
		return nil, err
	}
	if value.Obj(raw)["default_branch"] != base {
		return nil, errors.New("draft must target current default branch")
	}
	for _, ref := range []struct {
		name string
		tip  any
	}{{head, a["branch_sha"]}, {base, a["base_sha"]}} {
		raw, err := p.API.Call(ctx, "GET", root+"/git/ref/heads/"+url.PathEscape(ref.name), nil)
		if err != nil {
			return nil, err
		}
		if !sha.MatchString(value.String(ref.tip)) || value.Obj(value.Obj(raw)["object"])["sha"] != ref.tip {
			return nil, errors.New("draft branch tip changed")
		}
	}
	if !before {
		return nil, nil
	}
	rows, err := p.draftCandidates(ctx, a)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		m := value.Obj(row)
		if m["state"] != "closed" || !positive(m["id"]) {
			return nil, errors.New("existing open or unidentified draft candidate")
		}
	}
	return ids(rows), nil
}

func (p GitHubPublisher) observeCreatedDraft(ctx context.Context, op, a, expected value.Map) (any, error) {
	rows, err := p.draftCandidates(ctx, a)
	if err != nil {
		return nil, err
	}
	prior := value.List(expected["existing"])
	if prior == nil {
		return nil, errors.New("missing draft candidate inventory")
	}
	pr := value.String(a["pr"])
	prefix := pr[:strings.LastIndex(pr, "/pull/")]
	root, _, _ := endpoint(pr)
	repo := strings.TrimPrefix(root, "repos/")
	var receipt value.Map
	for _, raw := range rows {
		m := value.Obj(raw)
		if contains(prior, m["id"]) {
			continue
		}
		h, b := value.Obj(m["head"]), value.Obj(m["base"])
		link := prefix + "/pull/" + strconv.Itoa(value.Int(m["number"]))
		if receipt != nil || !positive(m["id"]) || !positive(m["number"]) || !strings.EqualFold(value.String(m["html_url"]), link) || link == pr ||
			m["state"] != "open" || m["draft"] != true || m["title"] != a["title"] || m["body"] != a["body"] ||
			!value.Equal(value.Obj(m["user"])["id"], a["actor_id"]) ||
			h["ref"] != a["head_branch"] || h["sha"] != a["branch_sha"] || b["ref"] != a["base_branch"] || b["sha"] != a["base_sha"] ||
			!strings.EqualFold(value.String(value.Obj(h["repo"])["full_name"]), repo) ||
			!strings.EqualFold(value.String(value.Obj(b["repo"])["full_name"]), repo) {
			return nil, errors.New("new draft candidate is ambiguous or differs from the approved request")
		}
		receipt = value.Map{"id": m["id"], "url": link, "head": h["sha"], "draft": true}
	}
	response := value.Obj(op["response"])
	if receipt == nil || op["receipt"] != nil && !value.Equal(receipt, op["receipt"]) ||
		op["response"] != nil && (!value.Equal(receipt["id"], response["id"]) || !strings.EqualFold(value.String(response["html_url"]), value.String(receipt["url"]))) {
		return nil, errors.New("original draft absent or identity changed")
	}
	return receipt, nil
}
