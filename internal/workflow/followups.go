package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/feedback"
	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Followups reobserves the discussion for each inspection or assessment.
// It cannot prepare or execute a publication operation.
func (r *Runtime) Followups(ctx context.Context, action string, input value.Map) (value.Map, error) {
	snapshots := feedback.Snapshots{Directory: r.Directory, Locations: r.Locations, API: r.API, Repository: r.Repository, PR: r.PR}
	switch action {
	case "collect":
		return snapshots.Collect(ctx, input)
	case "view", "verify":
		return snapshots.Evidence(ctx, input, action == "verify")
	}
	if action == "threads" {
		return snapshots.Threads(ctx, input)
	}
	if action == "conversation" {
		return snapshots.Conversation(ctx, input)
	}
	if action != "inspect" && action != "plan" {
		return nil, errors.New("feedback requires threads, conversation, collect, view, verify, inspect or plan")
	}
	return r.followups(ctx, action, input, nil)
}

func (r *Runtime) followups(ctx context.Context, action string, input, options value.Map) (value.Map, error) {
	if action != "inspect" && action != "plan" && action != "verify-discussion" {
		return nil, errors.New("feedback requires inspect or plan")
	}
	p, err := r.pull(ctx)
	if err != nil {
		return nil, err
	}
	journal, err := r.publicationJournal()
	if err != nil {
		return nil, err
	}
	before, err := r.feedback(ctx, Request{})
	if err != nil {
		return nil, err
	}
	inspection, err := feedback.Inspect(ctx, r.API, p, r.Directory, value.Obj(before.Report["conversation"]), journal)
	if err != nil {
		return nil, err
	}
	report := inspection.Report(input["full_commits"] == true)
	if action == "verify-discussion" {
		// Pass only public-facing text from relevant original intents. The
		// operation digest already binds it to this exact inspection.
		for _, raw := range value.List(report["operations"]) {
			op := value.Obj(raw)
			switch op["kind"] {
			case "post-review", "reply-inline", "reply-comment":
				record, err := journal.Load(value.String(op["path"]))
				if err != nil {
					return nil, err
				}
				if value.MustDigest(record) != op["sha256"] {
					return nil, errors.New("original operation changed")
				}
				approved := value.Obj(value.Obj(record["request"])["approved"])
				op["body"] = approved["body"]
				op["comments"] = approved["comments"]
			}
		}
	}
	if action == "plan" {
		settings, err := r.Engine.Config.Effective(incomingOwner, r.Repository, r.Engine.Upstream, options)
		if err != nil {
			return nil, err
		}
		perms := value.Obj(settings.Options["permissions"])
		report, err = inspection.Plan(input, perms["reply_to_feedback"] == true, perms["post_review"] == true)
		if err != nil {
			return nil, err
		}
		var comments []any
		for _, raw := range value.List(report["findings"]) {
			row := value.Obj(raw)
			if row["status"] == "review_candidate" {
				comments = append(comments, row["comment"])
			}
		}
		if len(comments) > 0 {
			publisher := publication.GitHubPublisher{API: r.API}
			if err := publisher.ValidateComments(ctx, value.Map{"pr": p.URL, "comments": comments}); err != nil {
				return nil, err
			}
		}
	}
	after, err := r.feedback(ctx, Request{})
	if err != nil {
		return nil, err
	}
	if after.Report["fingerprint"] != inspection.Discussion {
		return nil, errors.New("discussion changed during inspection")
	}
	fresh, err := r.pull(ctx)
	if err != nil {
		return nil, err
	}
	if err := (github.LifecyclePin{Pull: p}).Check(github.LifecyclePin{Pull: fresh}, true, true, true); err != nil {
		return nil, err
	}
	if err := inspection.CheckJournal(ctx, journal); err != nil {
		return nil, err
	}
	return report, nil
}
