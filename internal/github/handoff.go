package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// MergedRevision observes the immutable merged PR and proves the merge
// belongs to its target. This is not attribution of a pending App write.
func MergedRevision(ctx context.Context, api API, repo string, n int) (value.Map, error) {
	root := "repos/" + strings.TrimPrefix(repo, "github.com/")
	route := fmt.Sprintf("%s/pulls/%d", root, n)
	link := fmt.Sprintf("https://%s/pull/%d", repo, n)
	read := func() (value.Map, error) {
		raw, err := api.Call(ctx, "GET", route, nil)
		if err != nil {
			return nil, err
		}
		m := value.Obj(raw)
		base := value.Obj(m["base"])
		head := value.Obj(m["head"])
		if !value.Equal(m["number"], n) || !strings.EqualFold(value.String(m["html_url"]), link) || m["state"] != "closed" || !strings.EqualFold("github.com/"+value.String(value.Obj(base["repo"])["full_name"]), repo) {
			return nil, errors.New("closed PR identity changed")
		}
		if m["merged"] == false {
			return nil, nil
		}
		actor := value.Int(value.Obj(m["merged_by"])["id"])
		if _, err = time.Parse(time.RFC3339, value.String(m["merged_at"])); err != nil || m["merged"] != true || actor <= 0 || !value.Equal(actor, value.Obj(m["merged_by"])["id"]) || !reviewSHA.MatchString(value.String(m["merge_commit_sha"])) || !reviewSHA.MatchString(value.String(head["sha"])) || !value.Text(base["ref"]) {
			return nil, errors.New("incomplete merged revision")
		}
		return value.Map{"pr": link, "head": head["sha"], "base": base["ref"], "commit": m["merge_commit_sha"], "actor": actor, "merged_at": m["merged_at"]}, nil
	}
	row, err := read()
	if err != nil || row == nil {
		return nil, err
	}
	raw, err := api.Call(ctx, "GET", root+"/git/ref/heads/"+url.PathEscape(value.String(row["base"])), nil)
	if err != nil {
		return nil, err
	}
	tip := value.String(value.Obj(value.Obj(raw)["object"])["sha"])
	if !reviewSHA.MatchString(tip) {
		return nil, errors.New("missing post-merge target")
	}
	if tip != row["commit"] {
		raw, err = api.Call(ctx, "GET", root+"/compare/"+value.String(row["commit"])+"..."+tip, nil)
		if err != nil || value.Obj(raw)["status"] != "ahead" || value.Obj(value.Obj(raw)["merge_base_commit"])["sha"] != row["commit"] {
			return nil, errors.Join(err, errors.New("merged revision not verified on target"))
		}
	}
	fresh, err := read()
	if err != nil || !value.Equal(row, fresh) {
		return nil, errors.Join(err, errors.New("merge changed during observation"))
	}
	return row, nil
}
