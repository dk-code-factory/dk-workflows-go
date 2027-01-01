package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const splitSkill = "dk-workflows:dk-commit-split"

type commitPolicySelection struct {
	prompt string
	call   *config.Invocation
}

func (r *Runtime) selectCommitPolicy(raw any) (commitPolicySelection, error) {
	if raw == nil {
		return commitPolicySelection{}, nil
	}
	if prompt, exists := value.Obj(raw)["prompt"]; exists {
		text := strings.TrimSpace(value.String(prompt))
		if len(value.Obj(raw)) != 1 || text == "" || len(text) > 64<<10 || strings.ContainsRune(text, 0) {
			return commitPolicySelection{}, errors.New("invalid commit policy prompt")
		}
		// JSON-shaped policies retain their original strict deterministic parser.
		if json.Valid([]byte(text)) || strings.ContainsAny(text[:1], "{[\"") {
			return commitPolicySelection{}, nil
		}
		return commitPolicySelection{prompt: value.String(prompt)}, nil
	}
	call, err := config.ParseInvocation(raw)
	if err != nil {
		return commitPolicySelection{}, err
	}
	call, err = r.Engine.Config.Configured(call, r.Repository, r.Engine.Upstream)
	if err != nil {
		return commitPolicySelection{}, err
	}
	if call.Role != "" && call.Role != "reviewer" || isComposite(call.Skill) || r.Engine.isController(Request{Invocation: call}) {
		return commitPolicySelection{}, errors.New("commit policy must select a read-only native provider")
	}
	call.Required = true
	return commitPolicySelection{call: &call}, nil
}

func validProviderReport(report value.Map) error {
	if report["complete"] != true || value.List(report["findings"]) == nil || fixConcerns(Outcome{Report: report}) || !value.Text(report["policy_prompt"]) || len(value.String(report["policy_prompt"])) > 64<<10 || strings.ContainsRune(value.String(report["policy_prompt"]), 0) {
		return errors.New("commit policy provider requires a complete supported prompt without concerns")
	}
	if raw, exists := report["blockers"]; exists && (value.List(raw) == nil || len(value.List(raw)) != 0) {
		return errors.New("commit policy provider blocked")
	}
	return nil
}

// Resolve semantic guidance before the ordinary whole-series assessment.
// No provider can grant authority to write, regroup or replace history.
func (r *Runtime) commitGuidance(ctx context.Context, parent Request, id, governing string, inputs, local value.Map) (*gitstate.CommitPolicyProof, error) {
	split, err := r.Engine.Config.Effective(splitSkill, r.Repository, r.Engine.Upstream, local)
	if err != nil {
		return nil, err
	}
	selection, err := r.selectCommitPolicy(split.Options["policy"])
	if err != nil {
		return nil, err
	}
	if selection.call == nil && selection.prompt == "" {
		return nil, nil
	}
	proof := &gitstate.CommitPolicyProof{Configuration: governing, Prompt: selection.prompt}
	if selection.call != nil {
		providerInputs := value.Obj(value.Clone(inputs))
		delete(providerInputs, "policy_prompt")
		delete(providerInputs, "policy_digest")
		provider := ciChild(parent, id+"/policy", "reviewer", "", providerInputs)
		provider.Invocation = *selection.call
		provider.cleanupOptions = local
		provider.Invocation.Instructions += "\nDerive the commit policy from the pinned history, selected configuration and current scope. Return complete, policy_prompt, findings, blockers, evidence and checklist. Do not edit or execute Git."
		provider.Validate = validProviderReport
		out, err := r.Engine.execute(ctx, provider, []string{config.DevelopSkill})
		if err != nil || !outcomeSatisfied(out) || len(out.NativeEvidence) == 0 {
			return nil, errors.Join(err, errors.New("commit policy provider lacks native evidence"))
		}
		if err := validProviderReport(out.Report); err != nil {
			return nil, err
		}
		proof.Prompt = value.String(out.Report["policy_prompt"])
		proof.Receipt = value.Obj(value.Clone(out.NativeEvidence))
		if err := proof.Verify(ctx, r.Locations, id); err != nil {
			return nil, err
		}
	}
	_, fresh, err := r.scopedCommitSettings(local)
	if err != nil || fresh != governing {
		return nil, errors.Join(err, errors.New("commit policy changed during preparation"))
	}
	return proof, nil
}

func bindCommitGuidance(child *Request, proof *gitstate.CommitPolicyProof) {
	if proof == nil {
		return
	}
	child.Inputs["policy_prompt"] = proof.Prompt
	child.Inputs["policy_digest"] = value.MustDigest(proof)
	child.Invocation.Instructions += " Apply policy_prompt to the complete series in addition to deterministic rules and return the exact policy_digest. Report conflicts as concerns."
	if child.Binding != nil && child.Binding.Inputs != nil {
		labels := append([]string{}, (*child.Binding.Inputs)...)
		for _, label := range []string{"policy_prompt", "policy_digest"} {
			if !inputSelected(*child, label) {
				labels = append(labels, label)
			}
		}
		child.Binding = &StageBinding{Paths: child.Binding.Paths, Inputs: &labels}
	}
}
