package workflow

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const partitionSkill = "dk-workflows:dk-pr-split"

func (r *Runtime) partitionContext(ctx context.Context, opts value.Map) (value.Map, error) {
	pin, err := github.ObserveLifecycle(ctx, r.API, r.Repository, r.PR)
	if err != nil {
		return nil, err
	}
	p := pin.Pull
	settings, err := r.Engine.Config.Effective(partitionSkill, r.Repository, r.Engine.Upstream, opts)
	if err != nil {
		return nil, err
	}
	saved, err := r.Engine.Config.Partition(r.Repository, r.Engine.Upstream, r.PR)
	if err != nil {
		return nil, err
	}
	meta, err := r.API.Call(ctx, "GET", "repos/"+p.Repository, nil)
	if err != nil {
		return nil, err
	}
	def := value.String(value.Obj(meta)["default_branch"])
	if def == "" || !strings.EqualFold(value.String(value.Obj(meta)["full_name"]), p.Repository) {
		return nil, errors.New("repository default branch unavailable")
	}
	series, err := gitstate.InspectSeries(ctx, r.Directory, p.BaseTip, p.Head)
	if err != nil {
		return nil, err
	}
	added, err := gitstate.AddedLines(ctx, r.Directory, value.String(series["merge_base"]), p.Head)
	if err != nil {
		return nil, err
	}
	discussion, err := github.Conversation(ctx, r.API, p)
	if err != nil {
		return nil, err
	}
	fresh, err := r.pull(ctx)
	if err != nil {
		return nil, err
	}
	if err := pin.Check(github.LifecyclePin{Pull: fresh}, true, true, true); err != nil || p.Title != fresh.Title || p.Body != fresh.Body || p.AuthorID != fresh.AuthorID {
		return nil, errors.Join(err, errors.New("partition source changed"))
	}
	result := value.Map{"pr": r.PR, "head": p.Head, "target": p.BaseTip, "base": p.BaseRef, "branch": p.HeadRef, "repository": p.HeadRepository, "author": p.AuthorID, "title": p.Title, "body": p.Body, "default": def, "series": series, "discussion": discussion, "added_lines": added, "threshold_reached": added >= value.Int(settings.Options["added_lines_threshold"]), "options": settings.Options, "saved": saved}
	result["context"] = value.MustDigest(result)
	return result, nil
}

func partitionMode(snapshot, proposal value.Map) (string, error) {
	saved := value.Obj(snapshot["saved"])
	policy := value.Obj(saved["policy"])
	if proposal["context"] != snapshot["context"] || !value.Text(proposal["reason"]) {
		return "", errors.New("current partition context and reason required")
	}
	if proposal["behavior"] == "retain" {
		return "retain", nil
	}
	if policy["enabled"] != true {
		return "", errors.New("partition disabled for this PR")
	}
	if value.Text(policy["instructions"]) && !value.Text(proposal["application"]) {
		return "", errors.New("explain how the recorded conditions apply")
	}
	behavior := value.String(proposal["behavior"])
	switch behavior {
	case "evacuate_unrelated":
	case "split_related":
		if snapshot["threshold_reached"] != true {
			return "", errors.New("related split below the configured threshold")
		}
	default:
		return "", errors.New("unknown partition behavior")
	}
	mode := value.String(value.Obj(snapshot["options"])[behavior])
	if mode != "manual" && mode != "automatic" {
		return "", errors.New("disabled partition behavior")
	}
	if snapshot["base"] != snapshot["default"] {
		return "", errors.New("partition requires a default-branch target")
	}
	return mode, nil
}

func (r *Runtime) Partition(ctx context.Context, opts, proposal value.Map) (value.Map, error) {
	snapshot, err := r.partitionContext(ctx, opts)
	if err != nil {
		return nil, err
	}
	if len(proposal) == 0 {
		return snapshot, nil
	}
	mode, err := partitionMode(snapshot, proposal)
	if err != nil {
		return nil, err
	}
	report := value.Map{"context": snapshot["context"], "mode": mode, "reason": proposal["reason"], "application": proposal["application"], "publication_authority": false}
	if mode == "retain" {
		return report, nil
	}
	parts := value.List(proposal["parts"])
	proof, err := gitstate.VerifyPartition(ctx, r.Directory, value.String(snapshot["target"]), value.String(snapshot["head"]), value.String(snapshot["branch"]), value.String(snapshot["base"]), parts)
	if err != nil {
		return nil, err
	}
	for i, item := range parts {
		row := value.Obj(item)
		if !value.Text(row["reason"]) || !value.Text(row["validation"]) || !value.Text(row["ownership"]) {
			return nil, errors.New("each boundary needs a reason, ownership and validation evidence")
		}
		if i < len(parts)-1 && (!value.Text(row["title"]) || strings.ContainsAny(value.String(row["title"]), "\n\r") || !strings.Contains(value.String(row["body"]), r.PR)) {
			return nil, errors.New("draft title and description linking to the source PR required")
		}
	}
	action := value.MustDigest(value.Map{"pr": r.PR, "behavior": proposal["behavior"], "boundaries": proof["boundaries"]})
	for _, item := range value.List(value.Obj(snapshot["saved"])["declines"]) {
		decline := value.Obj(item)
		if decline["behavior"] == proposal["behavior"] && decline["action_id"] == action {
			return nil, errors.New("partition proposal previously declined")
		}
	}
	report["action_id"], report["proof"], report["parts"], report["behavior"] = action, proof, parts, proposal["behavior"]
	report["digest"] = value.MustDigest(report)
	return report, nil
}
