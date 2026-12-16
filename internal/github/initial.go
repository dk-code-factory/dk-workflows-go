package github

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ObserveInitialLifecycle has no invented PR identity. It observes a known
// source branch and target for the same integration machinery used by PR work.
// The caller independently observes the source through native Git as well.
func ObserveInitialLifecycle(ctx context.Context, api API, repository, branch, base, head string) (LifecyclePin, error) {
	var pin LifecyclePin
	subject, err := tasks.RepositoryIdentity(repository)
	if err != nil || subject["repository"] != repository || api == nil {
		return pin, errors.New("canonical initial repository and API required")
	}
	parts := strings.Split(repository, "/")
	repo := parts[1] + "/" + parts[2]
	p := Pull{Host: parts[0], Repository: repo, HeadRepository: repo, HeadRef: branch, BaseRef: base, Head: head, State: "open", Draft: true, lifecycleComplete: true}
	raw, err := api.Call(ctx, "GET", "repos/"+repo+"/git/ref/heads/"+url.PathEscape(base), nil)
	if err != nil {
		return pin, err
	}
	p.BaseTip = value.String(value.Obj(value.Obj(raw)["object"])["sha"])
	p.Base = p.BaseTip
	if len(p.Base) != 40 || strings.Trim(p.Base, "0123456789abcdef") != "" {
		return pin, errors.New("initial base unavailable")
	}
	if err = RequireWriteAccess(ctx, api, p); err != nil {
		return pin, err
	}
	return LifecyclePin{Pull: p}, nil
}
