package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Review proposals before any permission request or Git effect. The primary
// assessment counts as pass one. The proposal that survives is the only one
// submitted to both action gates.
func (r *Runtime) reviewRewrite(ctx context.Context, parent Request, scope gitstate.CommitScope, inputs value.Map, groups []gitstate.RewriteGroup) ([]gitstate.RewriteGroup, []value.Map, error) {
	settings, err := r.Engine.Config.Effective(splitSkill, r.Repository, r.Engine.Upstream, nil)
	if err != nil {
		return nil, nil, err
	}
	limit := value.Int(settings.Options["max_passes"])
	if limit < 1 || limit > 5 {
		return nil, nil, errors.New("invalid rewrite pass limit")
	}
	if limit == 1 {
		return groups, nil, nil
	}
	evidence := value.Obj(value.Clone(inputs))
	if err = gitstate.AttachCleanupPatches(ctx, r.Directory, value.Obj(evidence["whole_series"])); err != nil {
		return nil, nil, err
	}
	var receipts []value.Map
	for pass := 2; pass <= limit; pass++ {
		binding := gitstate.RewriteBinding(scope.Assessment, scope.Governing, groups, pass)
		assignment := value.Merge(evidence, value.Map{"proposal_digest": binding, "proposal": value.Clone(groups), "pass": pass, "max_passes": limit})
		child := ciChild(parent, gitstate.RewritePassID(scope.Task, pass), "reviewer", "Assess the full proposed rewrite against each original patch, final diff, source mapping, constraints, commit_rules and policy_prompt. Return complete, proposal_digest, reason, evidence, findings and checklist. For outcome unchanged give boundary_reasons as one text reason per proposed commit in order and omit rewrite_groups. For outcome revise return the complete corrected rewrite_groups in the exact proposal format. Report unresolved concerns as incomplete. Never edit, stage or publish.", assignment)
		child.Invocation.Skill = splitSkill
		child.Validate = func(report value.Map) error {
			_, _, err := gitstate.CheckRewritePass(groups, binding, report)
			return err
		}
		out, err := r.Engine.execute(ctx, child, []string{config.DevelopSkill})
		if err != nil || !outcomeSatisfied(out) || len(out.NativeEvidence) == 0 {
			return nil, nil, errors.Join(err, errors.New("rewrite review lacks completed native evidence"))
		}
		next, unchanged, err := gitstate.CheckRewritePass(groups, binding, out.Report)
		if err != nil {
			return nil, nil, err
		}
		receipts = append(receipts, value.Obj(value.Clone(out.NativeEvidence)))
		if unchanged {
			return groups, receipts, nil
		}
		groups = next
	}
	return nil, nil, errors.New("rewrite proposal still changing at configured pass limit")
}
