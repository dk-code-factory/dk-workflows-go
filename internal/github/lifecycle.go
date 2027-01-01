package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// LifecycleError is a controller disposition, not semantic work or permission
// to recreate a deleted branch, reopen a PR, or replay an uncertain mutation.
type LifecycleError struct {
	Code, Recovery string
	Err            error
}

func (e *LifecycleError) Error() string {
	diagnostic := e.Code + ": " + e.Recovery
	if e.Err != nil {
		diagnostic += ": " + e.Err.Error()
	}
	return diagnostic
}
func (e *LifecycleError) Unwrap() error { return e.Err }

func lifecycleError(code, recovery string, err error) error {
	return &LifecycleError{Code: code, Recovery: recovery, Err: err}
}

// LifecyclePin is transient controller evidence. It does not replace consumed
// source captures, original reports, native receipts or retained allowances.
type LifecyclePin struct{ Pull Pull }

func active(p Pull) error {
	if !p.lifecycleComplete {
		return lifecycleError("lifecycle_unavailable", "retry a complete live lifecycle read; success is unknown", nil)
	}
	if p.Merged {
		return lifecycleError("pr_merged", "stop development/publication; replacement requires a new authorized action", nil)
	}
	if p.State == "closed" {
		return lifecycleError("pr_closed", "stop development/publication; reopening requires a new authorized action", nil)
	}
	return nil
}

// ObservePullMetadata classifies one actual returned PR object before unrelated
// payload checks or target reads can discard a complete terminal observation.
// Missing/malformed source or lifecycle fields remain unknown, not deletion.
// An empty source ref with a non-null repository is malformed; a validated
// explicit null source repository is deletion evidence.
func ObservePullMetadata(repository, pr string, raw any) (Pull, error) {
	p, err := decodePullMetadata(repository, pr, raw)
	if err != nil {
		return p, lifecycleError("lifecycle_unavailable", "obtain complete original PR metadata", err)
	}
	if err = active(p); err != nil {
		return p, err
	}
	if p.HeadRepository == "" || p.HeadRef == "" {
		return p, lifecycleError("branch_deleted", "block dependent work; branch recreation requires a new authorized action", nil)
	}
	return p, nil
}

// FetchLifecyclePull reads one active PR and its target. Callers collecting
// paginated evidence compare the reads on either side with LifecyclePin.Check.
func FetchLifecyclePull(ctx context.Context, api API, repository, pr string) (Pull, error) {
	p, err := pullSubject(repository, pr)
	if err != nil {
		return p, err
	}
	raw, err := api.Call(ctx, "GET", fmt.Sprintf("repos/%s/pulls/%d", p.Repository, p.Number), nil)
	if err != nil {
		return p, lifecycleError("lifecycle_unavailable", "restore original PR metadata access", err)
	}
	p, err = ObservePullMetadata(repository, pr, raw)
	if err != nil {
		return p, err
	}
	if g, ok := servicepolicy.Bound(ctx); ok && g.Pull().Number > 0 {
		pin := g.Pull()
		if g.PullURL() != p.URL || p.AuthorID != pin.Author || !strings.EqualFold(p.HeadRepository, pin.Repository) || p.HeadRef != pin.Branch || p.BaseRef != pin.BaseBranch || g.Incoming() && (p.Head != pin.Head || p.Base != pin.Base) {
			return p, errors.New("PR event identity or review revision changed")
		}
	}
	p, err = enrichPullTarget(ctx, api, p)
	if err != nil {
		return p, lifecycleError("lifecycle_unavailable", "restore live target access", err)
	}
	if g, ok := servicepolicy.Bound(ctx); ok && g.Incoming() && g.Pull().Target != p.BaseTip {
		return p, errors.New("incoming PR target changed")
	}
	return p, nil
}

func lifecycleReadError(recovery string, err error) error {
	var lifecycle *LifecycleError
	if errors.As(err, &lifecycle) {
		return err
	}
	return lifecycleError("lifecycle_unavailable", recovery, err)
}

// ObserveLifecycle reads PR metadata and target ref, then head ref, then PR
// metadata and target ref again. The head-ref read lies between PR reads;
// the final target read follows the second PR read. GitHub offers no atomic
// PR+ref snapshot; changes between requests or after the final read can remain
// undetected. Callers must also reobserve at acceptance/dispatch.
// A failed ref read (including a hidden resource) stays unknown, never absent
// success. A null head repository explicitly establishes branch deletion.
func ObserveLifecycle(ctx context.Context, api API, repository, pr string) (LifecyclePin, error) {
	return ObserveSelectedLifecycle(ctx, api, repository, pr, true, true, true)
}

// ObserveSelectedLifecycle scopes version consistency to consumed PR pins at
// every read, including the head-ref/PR comparison. Ref availability and PR
// identity, state and draft safety remain mandatory for source-local work too.
func ObserveSelectedLifecycle(ctx context.Context, api API, repository, pr string, head, base, target bool) (LifecyclePin, error) {
	var pin LifecyclePin
	if api == nil {
		return pin, lifecycleError("lifecycle_unavailable", "restore GitHub access and retry observation", nil)
	}
	p, err := FetchLifecyclePull(ctx, api, repository, pr)
	if err != nil {
		return pin, lifecycleReadError("restore GitHub access and retry observation; do not infer success", err)
	}
	if err = active(p); err != nil {
		return pin, err
	}
	if p.HeadRepository == "" || p.HeadRef == "" {
		return pin, lifecycleError("branch_deleted", "block dependent work; branch recreation requires a new authorized action", nil)
	}
	ref := "repos/" + p.HeadRepository + "/git/ref/heads/" + url.PathEscape(p.HeadRef)
	if g, ok := servicepolicy.Bound(ctx); ok && g.Incoming() && p.HeadRepository != p.Repository {
		ref = fmt.Sprintf("repos/%s/git/ref/pull/%d/head", p.Repository, p.Number)
	}
	raw, err := api.Call(ctx, "GET", ref, nil)
	if err != nil {
		return pin, lifecycleError("branch_unavailable", "restore branch/access and reobserve; never recreate implicitly", err)
	}
	headTip := value.String(value.Obj(value.Obj(raw)["object"])["sha"])
	if headTip == "" {
		return pin, lifecycleError("branch_unavailable", "obtain a complete live branch read; never recreate implicitly", nil)
	}
	if head && headTip != p.Head {
		return pin, lifecycleError("head_changed", "refresh affected evidence; external-push integration requires its controller", nil)
	}
	fresh, err := FetchLifecyclePull(ctx, api, repository, pr)
	if err != nil {
		return pin, lifecycleReadError("retry observation; lifecycle changed or access is unavailable", err)
	}
	if err = active(fresh); err != nil {
		return pin, err
	}
	if fresh.HeadRepository == "" || fresh.HeadRef == "" {
		return pin, lifecycleError("branch_deleted", "block dependent work; branch recreation requires a new authorized action", nil)
	}
	pin.Pull = p
	if err = pin.Check(LifecyclePin{Pull: fresh}, head, base, target); err != nil {
		return LifecyclePin{}, err
	}
	return pin, nil
}

// Check scopes each consumed PR pin separately from mandatory lifecycle safety.
// Local-only semantic evidence need not be invalidated by unrelated pushes.
func (p LifecyclePin) Check(current LifecyclePin, head, base, target bool) error {
	a, b := p.Pull, current.Pull
	if err := active(b); err != nil {
		return err
	}
	if a.HeadRepositoryID != b.HeadRepositoryID || a.BaseRepositoryID != b.BaseRepositoryID || a.URL != b.URL || a.HeadRef != b.HeadRef || a.HeadRepository != b.HeadRepository || a.BaseRef != b.BaseRef {
		return lifecycleError("pr_identity_changed", "block dependent work and reconcile the original PR identity", nil)
	}
	if head && a.Head != b.Head {
		return lifecycleError("head_changed", "refresh affected evidence; external-push integration requires its controller", nil)
	}
	if base && a.Base != b.Base {
		return lifecycleError("base_changed", "refresh affected evidence against the current target", nil)
	}
	if target && a.BaseTip != b.BaseTip {
		return lifecycleError("target_changed", "refresh affected evidence against the current target", nil)
	}
	if a.Draft != b.Draft {
		return lifecycleError("draft_changed", "reconcile readiness obligations before continuing", nil)
	}
	return nil
}

// RequireWriteAccess is for controller-owned editing/readiness boundaries.
// Comments/reviews can use lower GitHub privileges and retain their own policy
// authorizer plus actual API errors. Missing permissions remain uncertainty.
func RequireWriteAccess(ctx context.Context, api API, p Pull) error {
	if api == nil {
		return lifecycleError("permission_unavailable", "restore GitHub access and reobserve", nil)
	}
	raw, err := api.Call(ctx, "GET", "repos/"+p.Repository, nil)
	if err != nil {
		return lifecycleError("permission_unavailable", "restore GitHub access and reobserve", err)
	}
	allowed, known := value.Obj(value.Obj(raw)["permissions"])["push"].(bool)
	if !known {
		return lifecycleError("permission_unavailable", "obtain current repository permission evidence", nil)
	}
	if !allowed {
		return lifecycleError("permission_lost", "block dependent writes until current access and authorization are restored", nil)
	}
	return nil
}

// ResidualRace preserves a possible effect when an unguarded GitHub mutation
// races a lifecycle change. It never authorizes replay or asserts rollback.
func ResidualRace(err error) error {
	return lifecycleError("publication_residual_race", "mutation may have applied; reconcile read-only and refresh affected evidence; do not resend", err)
}

func LifecycleDisposition(err error) value.Map {
	var e *LifecycleError
	if errors.As(err, &e) {
		return value.Map{"code": e.Code, "recovery": e.Recovery}
	}
	return value.Map{"code": "lifecycle_unavailable", "recovery": "retry observation; success remains unknown"}
}
