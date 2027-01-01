package workflow

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (r *Runtime) ownershipInvocation(author int, host string, actor int, options value.Map) (string, string, config.Invocation, error) {
	const router = "dk-workflows:dk-pr-iter"
	settings, err := r.Engine.Config.Effective(router, r.Repository, r.Engine.Upstream, options)
	if err != nil {
		return "", "", config.Invocation{}, err
	}
	key, err := Route(author, host, actor, value.List(settings.Options["personal_accounts"]))
	if err != nil {
		return "", "", config.Invocation{}, err
	}
	call, err := config.ParseInvocation(value.Obj(settings.Options["routes"])[key])
	if err == nil && call.Skill == router {
		err = errors.New("recursive ownership route")
	}
	return key, settings.RouteNames[key], call, err
}

// InspectRoute is an advisory read. Execution must reacquire lifecycle pins.
func (r *Runtime) InspectRoute(ctx context.Context, options value.Map) (value.Map, error) {
	subject, err := tasks.Identity(r.Repository, r.PR)
	if err != nil {
		return nil, err
	}
	pr := value.String(subject["pr"])
	repo := value.String(subject["repository"])
	host, name, _ := strings.Cut(repo, "/")
	number := pr[strings.LastIndexByte(pr, '/')+1:]
	raw, err := r.API.Call(ctx, "GET", "repos/"+name+"/pulls/"+number, nil)
	if err != nil {
		return nil, err
	}
	m := value.Obj(raw)
	head := value.String(value.Obj(m["head"])["sha"])
	if !strings.EqualFold(value.String(m["html_url"]), pr) || !value.Equal(m["number"], value.Int(m["number"])) || strconv.Itoa(value.Int(m["number"])) != number || len(head) != 40 || strings.Trim(head, "0123456789abcdef") != "" {
		return nil, errors.New("PR routing identity unavailable")
	}
	account, err := r.API.Call(ctx, "GET", "user", nil)
	if err != nil {
		return nil, err
	}
	actor, author := value.Obj(account), value.Obj(m["user"])
	for _, a := range []value.Map{actor, author} {
		if !value.Text(a["login"]) || value.Int(a["id"]) <= 0 || !value.Equal(value.Int(a["id"]), a["id"]) {
			return nil, errors.New("complete numeric PR and actor identities required")
		}
	}
	key, process, inv, err := r.ownershipInvocation(value.Int(author["id"]), host, value.Int(actor["id"]), options)
	if err != nil {
		return nil, err
	}
	inv, err = r.Engine.Config.Configured(inv, repo, r.Engine.Upstream)
	if err != nil {
		return nil, err
	}
	result := value.Map{}
	if strings.HasPrefix(inv.Skill, "dk-workflows:") {
		effective, e := r.Engine.Config.Effective(inv.Skill, repo, r.Engine.Upstream, inv.Options)
		if e != nil {
			return nil, e
		}
		result["effective_options"] = effective.Options
	}
	identity := func(a value.Map) value.Map { return value.Map{"id": a["id"], "login": a["login"]} }
	return value.Merge(result, value.Map{"repository": repo, "pr": pr, "head": head, "host": host, "author": identity(author), "actor": identity(actor), "ownership": map[string]string{"own_pr": "mine", "other_pr": "others"}[key], "process": process, "skill": inv.Skill, "invocation": value.Clone(inv)}), nil
}
