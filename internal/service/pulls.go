package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/scheduler"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func currentPull(ctx context.Context, api github.API, g servicepolicy.Gate, n int) (servicepolicy.Gate, error) {
	if api == nil || n <= 0 {
		return g, errors.New("invalid PR event")
	}
	ctx = g.Bind(ctx)
	p, err := github.FetchLifecyclePull(ctx, api, g.Repository(), fmt.Sprintf("https://%s/pull/%d", g.Repository(), n))
	if err != nil {
		return g, err
	}
	actor, err := github.CurrentAccount(ctx, api)
	if err != nil {
		return g, err
	}
	gate, err := g.ForPull(servicepolicy.Pull{Number: n, Author: p.AuthorID, Actor: actor, Repository: strings.ToLower(p.HeadRepository), Branch: p.HeadRef, Head: p.Head, Base: p.Base, Target: p.BaseTip, BaseBranch: p.BaseRef})
	if err != nil || !gate.Incoming() || gate.CheckIntake() != nil {
		return gate, err
	}
	discussion, err := github.Conversation(ctx, api, p)
	if err != nil {
		return gate, err
	}
	threads, err := github.Threads(ctx, api, p)
	if err != nil {
		return gate, err
	}
	pin := gate.Pull()
	pin.Discussion = discussionWake(actor, discussion, threads)
	return g.ForPull(pin)
}

func pullAdmission(g servicepolicy.Gate, dir string, updated int64) (submission, *scheduler.Trigger) {
	skill, request := "dk-workflows:dk-pr-fix", "Maintain this authorized PR. Reconcile base movement, conflicts, feedback and CI using the configured workflow. Stop for missing authority."
	if g.Incoming() {
		skill, request = "dk-workflows:dk-pr-review", "Review this incoming PR independently. Verify findings against the exact revision. Never change contributor branches."
		// A review updates the issue timestamp. Avoid generating a second
		// review of the same revision in response to our own publication.
		updated = 0
	}
	t := &scheduler.Trigger{Kind: "pull", Number: g.Pull().Number, Source: value.MustDigest(g.Pull()), Updated: updated}
	key := fmt.Sprintf("event:pull:%d:%s", t.Number, value.MustDigest(t))
	return submission{Repository: g.Repository(), Key: key, Workflow: plugin.Input{Directory: dir, ManagedWorkspace: true, Skill: skill, Request: request, PR: g.PullURL()}}, t
}

func (s *Server) intakePull(ctx context.Context, p scheduler.Poll, gate servicepolicy.Gate, v github.Change) error {
	if v.Pull != nil && v.State == "closed" && servicepolicy.Check(gate.Bind(ctx), p.Repository, "monitor_merges") == nil {
		needed, err := s.Queue.NeedsMerge(ctx, p.Repository, v.Number)
		if err != nil || !needed {
			return err
		}
		row, err := github.MergedRevision(gate.Bind(ctx), s.GitHub(p.Repository, p.Directory), p.Repository, v.Number)
		if err != nil || row == nil {
			return err
		}
		if err := servicepolicy.Check(gate.Bind(ctx), p.Repository, "monitor_merges"); err != nil {
			return err
		}
		return s.Queue.SaveMerge(ctx, p.Repository, v.Number, row)
	}
	if v.Pull == nil || v.State != "open" || v.Updated.IsZero() {
		return nil
	}
	policy, err := gate.Current()
	if err != nil {
		return err
	}
	if !policy.Intake["incoming_prs"] && !policy.Intake["owned_prs"] {
		return nil
	}
	if s.GitHub == nil {
		return errors.New("missing PR event client")
	}
	g, err := currentPull(ctx, s.GitHub(p.Repository, p.Directory), gate, v.Number)
	if err != nil {
		var stop *github.LifecycleError
		if errors.As(err, &stop) && (stop.Code == "pr_closed" || stop.Code == "pr_merged" || stop.Code == "branch_deleted") {
			return nil
		}
		return err
	}
	if err = g.CheckIntake(); err != nil {
		return nil
	}
	sub, t := pullAdmission(g, p.Directory, v.Updated.UnixNano())
	exists, err := s.Queue.Submitted(ctx, p.Repository, sub.Key)
	if err != nil || exists {
		return err
	}
	spec, _, _, err := s.resolveTriggered(ctx, sub, t)
	if err != nil {
		return err
	}
	_, err = s.Queue.Submit(ctx, spec)
	return err
}

// The scheduler uses external changes to wake review. Publication still
// compares the full live discussion, including the App's own contributions.
func discussionWake(actor int, discussion value.Map, threads []any) string {
	external := value.Map{}
	own := map[int]bool{}
	for _, group := range []string{"comments", "reviews", "inline_comments"} {
		rows := []any{}
		for _, raw := range value.List(discussion[group]) {
			row := value.Obj(raw)
			if value.Equal(value.Obj(row["user"])["id"], actor) && row["state"] != "DISMISSED" {
				if group == "inline_comments" {
					own[value.Int(row["id"])] = true
				}
				continue
			}
			rows = append(rows, []any{row["id"], row["body"], row["state"], row["updated_at"], row["commit_id"], value.Obj(row["user"])["id"]})
		}
		external[group] = rows
	}
	states := []any{}
	for _, raw := range threads {
		thread := value.Obj(raw)
		comments := value.List(thread["comments"])
		if len(comments) == 1 && own[value.Int(value.Obj(comments[0])["databaseId"])] && thread["isResolved"] == false && thread["isOutdated"] == false {
			continue
		}
		states = append(states, []any{thread["id"], thread["isResolved"], thread["isOutdated"]})
	}
	external["threads"] = states
	return value.MustDigest(external)
}
