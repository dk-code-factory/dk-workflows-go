package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func (r *Runtime) bindSimplification(req Request) (Request, error) {
	if req.Role != "reviewer" {
		return req, errors.New("simplification requires a read-only reviewer")
	}
	settings, err := r.Engine.Config.Effective(config.Simplifier, r.Repository, r.Engine.Upstream, req.Invocation.Options)
	if err != nil {
		return req, err
	}
	priority := value.String(settings.Options["priority"])
	allow := value.Bool(settings.Options["allow_untouched_code"])
	req.Invocation.Instructions += fmt.Sprintf(`
Return only recommendations. An actionable finding needs path, positive line on the changed RIGHT side, description, complexity_reduced, edit_scope, priority_tradeoff, behavior_preservation, verification, priority %q and a boolean touches_untouched_code. Keep edits within changed hunks. The setting allow_untouched_code is %t. Only when true may you propose essential related edits outside the hunks, with a nonempty related_reason. Use deferred_observations for other opportunities. Return findings as an empty array if there are no actionable changes.`, priority, allow)
	previous := req.Validate
	req.Validate = func(report value.Map) error {
		if previous != nil {
			if err := previous(report); err != nil {
				return err
			}
		}
		if value.List(report["findings"]) == nil {
			return errors.New("simplification findings list required")
		}
		if raw, ok := report["deferred_observations"]; ok && value.List(raw) == nil {
			return errors.New("deferred observations must be a separate list")
		}
		for _, raw := range value.List(report["findings"]) {
			f := value.Obj(raw)
			for _, key := range []string{"path", "description", "complexity_reduced", "edit_scope", "priority_tradeoff", "behavior_preservation", "verification"} {
				if !value.Text(f[key]) {
					return fmt.Errorf("simplification finding needs %s", key)
				}
			}
			touches, ok := f["touches_untouched_code"].(bool)
			if !positivePublication(f["line"]) || f["priority"] != priority || !ok || touches && (!allow || !value.Text(f["related_reason"])) {
				return errors.New("simplification finding lacks a current anchor or violates governing priority or scope")
			}
		}
		return nil
	}
	return req, nil
}

// Check the proposed anchors against GitHub's actual PR patch. This read
// grants no authority to post a comment or modify the reviewed source.
func (r *Runtime) checkSimplification(ctx context.Context, req Request, report value.Map) error {
	if req.Validate == nil {
		return errors.New("missing simplification contract")
	}
	if err := req.Validate(report); err != nil {
		return err
	}
	comments := []any{}
	for _, raw := range value.List(report["findings"]) {
		f := value.Obj(raw)
		comments = append(comments, value.Map{"path": f["path"], "line": f["line"], "side": "RIGHT", "body": f["description"]})
	}
	if len(comments) == 0 {
		return nil
	}
	if req.lifecycle == nil || req.lifecycle.Pull.URL != r.PR || req.lifecycle.Pull.Head == "" || req.lifecycle.Pull.BaseTip == "" || req.lifecycle.Pull.Base == "" {
		return errors.New("simplification requires the pinned PR head, base and target")
	}
	publisher := publication.GitHubPublisher{API: r.API}
	if err := publisher.ValidateComments(ctx, value.Map{"pr": r.PR, "comments": comments}); err != nil {
		return err
	}
	current, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return err
	}
	return req.lifecycle.Check(current, true, true, true)
}
