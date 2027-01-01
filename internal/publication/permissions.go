package publication

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ConfigAuthorization re-reads the saved owning workflow permissions each time.
// This checks policy only; action prerequisites remain the publisher's job.
func ConfigAuthorization(loader config.Loader, owner, repository, upstream string, options value.Map) Authorizer {
	owner = config.CanonicalSkill(owner)
	return func(ctx context.Context, kind string, request value.Map) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if owner != "dk-workflows:dk-pr-fix" && owner != "dk-workflows:dk-pr-review" {
			return errors.New("publication requires its owning fix or incoming-review policy")
		}
		settings, err := loader.Effective(owner, repository, upstream, options)
		if err != nil {
			return err
		}
		permissions := value.Obj(settings.Options["permissions"])
		key := ""
		switch kind {
		case "dismiss-suggestion":
			key = "dismiss_suggestions"
		case "commit-suggestion":
			key = "push_commits"
		case "create-draft-pr":
			if owner != "dk-workflows:dk-pr-fix" {
				return errors.New("draft requires owned fix workflow")
			}
			key = "create_draft_prs"
		case "edit-pr":
			key = "edit_pr"
		case "resolve-thread":
			key = "resolve_threads"
		case "reply-inline", "reply-comment":
			key = "reply_to_feedback"
		case "request-review":
			key = "request_review"
		case "post-review":
			key = "post_review"
		case "merge-pr":
			if request["publication_authority"] == nil || request["authorize_merge"] != true {
				return errors.New("merge requires separate explicit authorization")
			}
			// The saved automatic merge switch does not grant or deny a
			// separately requested direct merge.
			return nil
		default:
			return errors.New("unsupported publication permission")
		}
		if permissions[key] != true {
			return errors.New("current workflow permission denies publication: " + key)
		}
		if kind == "post-review" && request["event"] == "APPROVE" && permissions["approve_pr"] != true {
			return errors.New("PR approval requires separate current permission")
		}
		return nil
	}
}
