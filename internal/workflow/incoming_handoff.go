package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/config"
	"github.com/dk-code-factory/dk-workflows-go/internal/servicepolicy"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Created only at the configured verification occurrence. Reports supplied
// through task inputs or a different semantic leaf cannot create this proof.
type incomingProof struct {
	inspection   value.Map
	verifier     Request
	followups    value.Map
	dispositions value.Map
	receipt      string
}

func incomingAction(skill string) bool {
	return skill == postReviewSkill || skill == publishSkill || skill == "dk-workflows:dk-ci-approve"
}

func incomingChild(owner config.Invocation, call config.Invocation) *config.Invocation {
	if owner.Skill == fixOwner && (call.Skill == issueProvider || call.Skill == legacyProvider || call.Skill == incomingProvider) {
		return &owner
	}
	if owner.Skill == incomingOwner && (call.Skill == incomingProvider || call.Skill == legacyProvider || call.Skill == issueProvider || incomingAction(call.Skill)) {
		return &owner
	}
	return nil
}

// Optional omissions do not fail an aggregate, but they still limit which
// review event can be sent. Only descend through engine-owned outcomes.
func partialIncomingCoverage(out Outcome) bool {
	if out.Optional && !outcomeSatisfied(out) {
		return true
	}
	children, _ := out.Report["tasks"].([]Outcome)
	for _, child := range children {
		if partialIncomingCoverage(child) {
			return true
		}
	}
	return false
}

func (r *Runtime) incomingPublication(ctx context.Context, request Request) (Outcome, error) {
	if err := ctx.Err(); err != nil {
		return Outcome{}, err
	}
	if request.Inputs["publication"] != nil {
		return Outcome{}, errors.New("incoming review cannot execute standalone publication payloads")
	}
	parent := request.incomingParent
	settings, err := r.Engine.Config.Effective(parent.Skill, r.Repository, r.Engine.Upstream, parent.Options)
	if err != nil {
		return Outcome{}, err
	}
	permissions := value.Obj(settings.Options["permissions"])
	if request.Invocation.Skill == publishSkill {
		if request.Inputs["analysis_only"] == true {
			return complete(request, value.Map{"publication": "analysis_only"}), nil
		}
		if g, ok := servicepolicy.Bound(ctx); ok && g.Incoming() {
			return complete(request, value.Map{"publication": "service_delivery_after_review"}), nil
		}
		if permissions["approve_pr"] == true || value.Obj(permissions["merge_pr"])["enabled"] == true {
			return Outcome{}, errors.New("approval and merge require separately bound publication authority and live prerequisites")
		}
		return complete(request, value.Map{"publication": "approval_and_merge_disabled"}), nil
	}
	if recovered, err := r.recoverIncoming(ctx, request); err != nil {
		return Outcome{ID: request.ID}, err
	} else if recovered != nil {
		out, err := needsRefresh(request.ID, errors.New("previous incoming publication reconciled, refresh discussion before posting"))
		out.Report["publication"] = recovered
		return out, err
	}
	var proof *incomingProof
	covered, partial := false, false
	for _, o := range request.incomingResults {
		if o.configuredReview && currentFixReview(o) {
			covered = true
		}
		if o.incomingProof != nil {
			proof = o.incomingProof
		}
		if partialIncomingCoverage(o) {
			partial = true
		}
		if !outcomeSatisfied(o) && !o.Optional {
			return Outcome{}, errors.New("required discovery or verification incomplete")
		}
	}
	if !covered || request.requiredReviewMissing {
		return Outcome{}, errors.New("incoming publication requires current ordinary reviewer coverage")
	}
	candidates := fixFindings(aggregate(request.ID, request.incomingResults))
	if len(candidates) == 0 {
		if err := cleanIncomingReview(request.incomingResults); err != nil {
			return Outcome{}, err
		}
		return complete(request, value.Map{"publication": "no_findings", "partial": partial}), nil
	}
	if proof == nil || proof.receipt == "" {
		return Outcome{}, errors.New("unverified findings cannot be posted")
	}
	confirmed, uncertain := []any{}, []any{}
	for _, raw := range candidates {
		id := value.String(value.Obj(raw)["id"])
		row := value.Obj(proof.dispositions[id])
		switch row["status"] {
		case "confirmed":
			confirmed = append(confirmed, row)
		case "uncertain":
			uncertain = append(uncertain, id)
		default:
			return Outcome{}, errors.New("review changed since independent verification")
		}
	}
	report := value.Map{"confirmed": confirmed, "uncertain": uncertain, "verification_receipt": proof.receipt, "partial": partial, "publication": "withheld"}
	if proof.followups != nil {
		report["followups"] = followupSummary(proof.followups)
	}
	if request.Inputs["analysis_only"] == true || permissions["post_review"] != true || len(confirmed) == 0 {
		return complete(request, report), nil
	}
	return r.postIncoming(ctx, request, proof, report)
}
