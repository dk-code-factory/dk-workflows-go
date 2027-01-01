package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// DecisionInstruction returns only an admitted prior direction. It grants no
// continuation, action or publication permissions to the consuming workflow.
func DecisionInstruction(ctx context.Context, loc storage.Locations, id, pr string) (string, error) {
	if !runID.MatchString(id) || pr == "" {
		return "", nil
	}
	w, err := tasks.OpenWorkflow(loc, id, "")
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(w.Root, "run.json"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var r record
	if err := decodeRecord(b, &r); err != nil {
		return "", err
	}
	if r.ID != id || r.Input.PR != pr || r.State != "succeeded" || r.ServicePolicy != "" || r.Development != nil {
		return "", nil
	}
	switch r.Input.Skill {
	case "dk-workflows:dk-pr-decisions", "dk-workflows:dk-pr-fix", "dk-workflows:dk-pr-iter":
	default:
		return "", nil
	}
	var direction string
	err = w.InspectPolicies(ctx, func(m value.Map) error {
		a := value.Obj(m["go_plugin_admission"])
		if a == nil {
			return nil
		}
		if a["id"] != id || a["skill"] != r.Input.Skill || a["input_digest"] != value.MustDigest(r.Input) {
			return errors.New("prior PR instruction differs from original admission")
		}
		direction = r.Input.Request
		return nil
	})
	return direction, err
}
