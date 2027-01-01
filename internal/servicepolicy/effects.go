package servicepolicy

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Merge and Release compare a controller-selected route to the policy ceiling.
// The controller remains responsible for live approvals and repository rules.
func (g Gate) Merge(route, method string) error {
	p, err := g.Current()
	if err != nil {
		return err
	}
	if p.Merge == "disabled" || route != p.Merge || method != "merge" && method != "squash" && method != "rebase" || p.Method != "repository_default" && p.Method != method {
		return errors.New("service merge route denied")
	}
	return nil
}
func (g Gate) Release(route string) error {
	p, err := g.Current()
	if err != nil {
		return err
	}
	if p.Releases == "disabled" || route != "prepare" && route != p.Releases {
		return errors.New("service release route denied")
	}
	return nil
}

func Local(ctx context.Context, boundary string) error {
	if err := BeforeEffect(ctx); err != nil {
		return err
	}
	g, ok := Bound(ctx)
	if !ok {
		return nil
	}
	switch boundary {
	case "apply":
		return Check(ctx, g.repo, "edit_code")
	case "stage", "commit":
		return Check(ctx, g.repo, "prepare_commits")
	case "push":
		return Check(ctx, g.repo, "push_commits")
	case "ready":
		return Check(ctx, g.repo, "mark_ready")
	case "publication":
		return Check(ctx, g.repo) // Exact effect is checked at journal dispatch.
	default:
		return errors.New("unknown service action")
	}
}

var pullNumber = regexp.MustCompile(`^[1-9][0-9]*$`)

// Dispatch is used only for a new send. Reading an existing uncertain receipt
// must remain possible after revocation.
func Dispatch(ctx context.Context, request value.Map) error {
	if err := BeforeEffect(ctx); err != nil {
		return err
	}
	g, ok := Bound(ctx)
	if !ok {
		return nil
	}
	kind, target := value.String(request["kind"]), value.String(request["target"])
	if g.pull.Number > 0 && target != g.PullURL() {
		return errors.New("publication outside admitted PR")
	}
	if g.Incoming() && kind != "post-review" && kind != "ci-approve" && kind != "reply-inline" && kind != "merge-pr" {
		return errors.New("incoming PR publication denied")
	}
	approved := value.Obj(request["approved"])
	switch kind {
	case "initial-push", "initial-draft":
		id, ok := strings.CutPrefix(target, "initial:"+g.repo+":")
		if !ok || id == "" {
			return errors.New("initial publication outside service repository")
		}
	case "create-issue", "update-issue", "release-dispatch", "release-pr":
		if target != g.repo {
			return errors.New("issue publication outside service repository")
		}
	default:
		number, ok := strings.CutPrefix(target, "https://"+g.repo+"/pull/")
		if !ok || !pullNumber.MatchString(number) {
			return errors.New("PR publication outside service repository")
		}
	}
	if other := approved["kind"]; other != nil && other != kind {
		return errors.New("service action kind changed")
	}
	if other := approved["pr"]; other != nil && other != target {
		return errors.New("service PR target changed")
	}
	switch kind {
	case "initial-push", "initial-draft":
		if g.regression != "" {
			if g.regressionCheck == nil {
				return errors.New("missing regression recheck")
			}
			if err := g.regressionCheck(ctx); err != nil {
				return err
			}
			return g.CheckIntake()
		}
		if g.Issue() != "" {
			return Check(ctx, g.repo, "generate_draft", "create_prs", "push_commits")
		}
	case "release-pr":
		if g.event != "requested" || !value.Text(approved["approval"]) || !value.Text(approved["source"]) {
			return errors.New("release PR authorization missing")
		}
		if err := g.Release("prepare"); err != nil {
			return err
		}
		return Check(ctx, g.repo, "push_commits", "create_prs", "mark_ready")
	case "release-dispatch":
		route := value.String(approved["route"])
		if g.event != "requested" || !value.Text(approved["approval"]) || !value.Text(approved["source"]) {
			return errors.New("invalid release dispatch authority")
		}
		switch approved["workflow"] {
		case "release-dry-run.yml":
			if route != "prepare" {
				return errors.New("invalid preview route")
			}
			if err := Check(ctx, g.repo, "release_preview"); err != nil {
				return err
			}
		case "release.yml", "release-publish.yml", "recover-github-release.yml":
			if route != "automatic" && route != "explicit" {
				return errors.New("invalid publication route")
			}
		default:
			return errors.New("unknown release workflow")
		}
		return g.Release(route)
	case "post-review":
		if approved["event"] == "APPROVE" {
			return Check(ctx, g.repo, "post_review", "approve_prs")
		}
		return Check(ctx, g.repo, "post_review")
	case "merge-pr":
		if route := value.String(approved["service_route"]); route != "" {
			if g.pull.Number == 0 || approved["head"] != g.pull.Head || approved["target"] != g.pull.Target || !value.Equal(approved["actor_id"], g.pull.Actor) || route != "owner_approval" && route != "repository_rules" {
				return errors.New("invalid automatic merge authority")
			}
			return g.Merge(route, value.String(approved["method"]))
		}
		if g.Incoming() {
			return errors.New("incoming job cannot claim explicit merge")
		}
		return g.Merge("explicit", value.String(approved["method"]))
	case "ci-repair-push":
		return Check(ctx, g.repo, "repair_ci", "push_commits")
	case "commit-suggestion":
		return Check(ctx, g.repo, "edit_code", "push_commits")
	}
	permission := map[string]string{
		"push": "push_commits", "initial-push": "push_commits", "integration-push": "push_commits", "fix-repair-push": "push_commits", "partition-push": "push_commits",
		"create-draft-pr": "create_prs", "initial-draft": "create_prs", "partition-draft": "create_prs", "mark-ready": "mark_ready", "convert-to-draft": "edit_pr",
		"ci-approve": "approve_fork_ci", "ci-rerun": "rerun_ci", "dismiss-suggestion": "dismiss_suggestions",
		"reply-inline": "respond_to_feedback", "reply-comment": "respond_to_feedback", "resolve-thread": "resolve_threads",
		"edit-pr": "edit_pr", "request-review": "request_reviews", "create-issue": "create_issues", "update-issue": "edit_issues",
	}[kind]
	if permission == "" {
		return errors.New("unsupported service publication")
	}
	return Check(ctx, g.repo, permission)
}

type effectKey struct{}

// WithEffectCheck permits readback while unresolved effects prevent new work.
func WithEffectCheck(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, effectKey{}, check)
}
func BeforeEffect(ctx context.Context) error {
	if gate, bound := Bound(ctx); bound && gate.controls != nil {
		if err := gate.controls.Check(ctx); err != nil {
			return err
		}
	}
	if check, ok := ctx.Value(effectKey{}).(func(context.Context) error); ok {
		return check(ctx)
	}
	return nil
}
