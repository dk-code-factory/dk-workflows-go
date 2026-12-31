package gitstate

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CommitPolicyProof binds the exact guidance consumed by the native assessment.
type CommitPolicyProof struct {
	Configuration string    `json:"configuration"`
	Prompt        string    `json:"prompt"`
	Receipt       value.Map `json:"receipt,omitempty"`
}

func (p *CommitPolicyProof) Verify(ctx context.Context, loc storage.Locations, task string) error {
	if !value.Text(p.Prompt) || !value.Text(p.Configuration) {
		return errors.New("missing semantic commit policy")
	}
	if p.Receipt == nil {
		return nil
	}
	raw, err := tasks.ValidateNativeReceiptOutput(ctx, loc, task+"/policy", p.Receipt)
	if err != nil {
		return err
	}
	report, err := value.StructuredReport(string(raw))
	if err != nil || report["complete"] != true || report["policy_prompt"] != p.Prompt || value.List(report["findings"]) == nil || len(value.List(report["blockers"])) > 0 || len(value.List(report["concerns"])) > 0 {
		return errors.New("original commit policy provider output unavailable or changed")
	}
	return tasks.ValidateChecklistReport(tasks.CompletionChecklist(), report)
}
