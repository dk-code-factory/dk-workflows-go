package gitstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func RewritePassID(task string, pass int) string {
	return fmt.Sprintf("%s/rewrite-pass-%d", task, pass)
}

func RewriteProposal(raw any) ([]RewriteGroup, error) {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var groups []RewriteGroup
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&groups); err != nil {
		return nil, err
	}
	return groups, nil
}

// CheckRewritePass is shared by live assessment and replay of the original
// native responses. A changed proposal needs a fresh assessment.
func CheckRewritePass(groups []RewriteGroup, binding string, report value.Map) ([]RewriteGroup, bool, error) {
	if report["complete"] != true || report["proposal_digest"] != binding || !value.Text(report["reason"]) || len(groups) == 0 {
		return nil, false, errors.New("rewrite pass lacks complete bound assessment")
	}
	for _, key := range []string{"findings", "concerns", "blockers"} {
		if v, ok := report[key]; ok && !value.Equal(v, []any{}) {
			return nil, false, errors.New("rewrite assessment has unresolved " + key)
		}
	}
	switch report["outcome"] {
	case "unchanged":
		if report["rewrite_groups"] != nil {
			return nil, false, errors.New("unchanged pass cannot replace the proposal")
		}
		reasons := value.List(report["boundary_reasons"])
		if len(reasons) != len(groups) {
			return nil, false, errors.New("every resulting boundary needs a reason")
		}
		for _, reason := range reasons {
			if !value.Text(reason) {
				return nil, false, errors.New("empty boundary reason")
			}
		}
		return groups, true, nil
	case "revise":
		next, err := RewriteProposal(report["rewrite_groups"])
		if err != nil || len(next) == 0 || len(next) > 128 || value.Equal(next, groups) {
			return nil, false, errors.Join(err, errors.New("expected a changed complete rewrite proposal"))
		}
		return next, false, nil
	default:
		return nil, false, errors.New("rewrite requires unchanged or revise disposition")
	}
}

func RewriteBinding(original value.Map, governing string, groups []RewriteGroup, pass int) string {
	return value.MustDigest(value.Map{"assessment": original, "configuration": governing, "groups": value.Clone(groups), "pass": pass})
}

func verifyRewritePasses(ctx context.Context, loc storage.Locations, p CommitPlan, raw any) error {
	groups, err := RewriteProposal(raw)
	if err != nil || len(groups) == 0 || len(p.RewritePasses) > 4 {
		return errors.Join(err, errors.New("invalid retained rewrite passes"))
	}
	for i, receipt := range p.RewritePasses {
		pass := i + 2
		original, err := tasks.ValidateNativeReceiptOutput(ctx, loc, RewritePassID(p.Task, pass), receipt)
		if err != nil {
			return err
		}
		report, err := value.StructuredReport(string(original))
		if err != nil {
			return err
		}
		if err = tasks.ValidateChecklistReport(tasks.CompletionChecklist(), report); err != nil {
			return err
		}
		var unchanged bool
		groups, unchanged, err = CheckRewritePass(groups, RewriteBinding(p.Assessment, p.Governing, groups, pass), report)
		if err != nil || unchanged != (i == len(p.RewritePasses)-1) {
			return errors.Join(err, errors.New("invalid rewrite stopping point"))
		}
	}
	if !value.Equal(groups, p.RewriteGroups) {
		return errors.New("rewrite groups differ from original native assessment")
	}
	return nil
}
