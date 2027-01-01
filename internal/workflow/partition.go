package workflow

import (
	"context"
	"errors"
	"maps"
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
	result := value.Map{"pr": r.PR, "head": p.Head, "target": p.BaseTip, "base": p.BaseRef, "base_sha": p.Base, "draft": p.Draft, "branch": p.HeadRef, "repository": p.HeadRepository, "author": p.AuthorID, "title": p.Title, "body": p.Body, "default": def, "series": series, "discussion": discussion, "added_lines": added, "threshold_reached": added >= value.Int(settings.Options["added_lines_threshold"]), "options": settings.Options, "saved": saved}
	binding := maps.Clone(result)
	binding["saved"] = value.Map{"policy": saved["policy"], "fingerprint": saved["fingerprint"]}
	result["context"] = value.MustDigest(binding)
	return result, nil
}

// Earlier assessments included the complete store revision. Only accept
// that digest when the original projection still matches byte for byte.
func acceptPriorPartitionContext(snapshot, proposal value.Map) {
	if proposal["context"] == snapshot["context"] || !value.Text(proposal["context"]) {
		return
	}
	saved := value.Obj(snapshot["saved"])
	prior := value.Map{"policy": saved["policy"], "declines": saved["declines"], "revision": saved["revision"], "history": saved["history"]}
	if saved["revision"] == "absent" {
		prior["history"] = nil
	}
	original := maps.Clone(snapshot)
	original["saved"] = prior
	delete(original, "context")
	if proposal["context"] == value.MustDigest(original) {
		snapshot["context"] = proposal["context"]
	}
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
	acceptPriorPartitionContext(snapshot, proposal)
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
	rules, policy, err := r.commitSettings()
	if err != nil {
		return nil, err
	}
	if err = gitstate.CheckPartitionTrees(ctx, r.Directory, proof); err != nil {
		return nil, err
	}
	checks := []any{}
	report["commit_policy"] = policy
	for i, item := range parts {
		boundary := value.Obj(value.List(proof["boundaries"])[i])
		from := value.String(boundary["target"])
		if lease := value.String(boundary["lease"]); lease != "" {
			from = lease
		}
		if _, err := gitstate.ValidateCommitSeries(ctx, r.Directory, from, value.String(boundary["head"]), rules); err != nil {
			return nil, err
		}
		row := value.Obj(item)
		check, err := partitionCheck(ctx, boundary, row["validation"])
		if err != nil {
			return nil, err
		}
		checks = append(checks, check)
		if !value.Text(row["reason"]) || !value.Text(row["ownership"]) {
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
	// The existing approval digest already covers complete original parts and
	// exact boundary pins. Derived checks do not change a retained approval.
	report["digest"] = value.MustDigest(report)
	report["checks"] = checks
	return report, nil
}

func (r *Runtime) PreparePartition(ctx context.Context, opts, input value.Map) (value.Map, error) {
	snapshot, err := r.partitionContext(ctx, opts)
	if err != nil {
		return nil, err
	}
	acceptPriorPartitionContext(snapshot, input)
	mode, err := partitionMode(snapshot, input)
	if err != nil || mode == "retain" {
		return nil, errors.Join(err, errors.New("enabled split required"))
	}
	rules, _, err := r.commitSettings()
	if err != nil {
		return nil, err
	}
	parts, err := gitstate.PreparePartition(ctx, r.Directory, value.String(snapshot["target"]), value.String(snapshot["head"]), value.String(snapshot["branch"]), value.String(snapshot["base"]), value.List(input["parts"]), rules)
	if err != nil {
		return nil, err
	}
	return value.Merge(input, value.Map{"parts": parts}), nil
}

func bindPartition(request Request) Request {
	snapshot := value.Obj(request.Inputs["pr_partition"])
	request.Invocation.Instructions += " Read inputs.pr_partition and the current scope. Return partition with context, behavior (retain, split_related or evacuate_unrelated), reason and application of any saved instructions. For a split give ordered parts with branch, base, paths, message, reason, ownership and a validation plan for each. Include a draft title and body linking to the original PR on each new branch. End with retained work on the original branch. This is an assessment only. Never claim publication or test execution."
	prior := request.Validate
	request.Validate = func(report value.Map) error {
		if prior != nil {
			if err := prior(report); err != nil {
				return err
			}
		}
		proposal := value.Obj(report["partition"])
		mode, err := partitionMode(snapshot, proposal)
		if err != nil {
			return err
		}
		if mode != "retain" && len(value.List(proposal["parts"])) < 2 {
			return errors.New("partition recommendation needs independent boundaries")
		}
		return nil
	}
	return request
}
