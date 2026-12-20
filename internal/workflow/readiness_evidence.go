package workflow

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var errReadinessStale = errors.New("retained PR readiness is stale")

func readinessCheckpointDigest(row value.Map) string {
	return value.MustDigest(value.Map{"result": row["result"], "consumed": row["consumed"], "native": row["native_result"]})
}

// Retain references to selected task originals rather than cloning the
// iteration report into the publication journal. Composite reports without a
// checkpoint contribute their children. The readiness digest stays stable
// across observations of those same immutable task completions.
func (r *Runtime) readinessCheckpoints(ctx context.Context, iteration Outcome, prefix string) (value.Map, error) {
	refs := value.Map{}
	err := r.Engine.Lifecycle.InspectPolicies(ctx, func(control value.Map) error {
		rows := value.Obj(control["tasks"])
		var collect func(Outcome) error
		collect = func(out Outcome) error {
			if !strings.HasPrefix(out.ID, prefix+"/") {
				return errors.New("iteration outcome leaves its owning task scope")
			}
			if omittedConfiguredReview(out) {
				return nil
			}
			row := value.Obj(rows[out.ID])
			if row != nil {
				if row["state"] != "succeeded" || row["result"] == nil {
					return errors.New("selected iteration checkpoint is incomplete")
				}
				refs[out.ID] = readinessCheckpointDigest(row)
			}
			children, composite := out.Report["tasks"].([]Outcome)
			if row == nil && !composite {
				return errors.New("selected iteration outcome lacks an original checkpoint")
			}
			for _, child := range children {
				if err := collect(child); err != nil {
					return err
				}
			}
			if validation, ok := out.Report["cycle_validation"].(Outcome); ok {
				if err := collect(validation); err != nil {
					return err
				}
			}
			return nil
		}
		return collect(iteration)
	})
	return refs, err
}

func (r *Runtime) verifyReadinessCheckpoints(ctx context.Context, refs value.Map, prefix string) ([]value.Map, error) {
	if len(refs) == 0 {
		return nil, errors.New("selected iteration checkpoint references are unavailable")
	}
	var selected []value.Map
	err := r.Engine.Lifecycle.InspectPolicies(ctx, func(control value.Map) error {
		tasks := value.Obj(control["tasks"])
		for id, digest := range refs {
			row := value.Obj(tasks[id])
			if !strings.HasPrefix(id, prefix+"/") || row["state"] != "succeeded" || readinessCheckpointDigest(row) != digest {
				return errors.Join(errReadinessStale, errors.New("selected iteration checkpoint changed"))
			}
			copy := value.Clone(row).(value.Map)
			copy["id"] = id
			selected = append(selected, copy)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var ciEvidence []value.Map
	var uses []integrationUse
	for _, row := range selected {
		id := value.String(row["id"])
		raw, err := r.Engine.Lifecycle.Outcome(row)
		if err != nil {
			return nil, err
		}
		var accepted Outcome
		if err = decodeOutcome(raw, &accepted); err != nil || accepted.ID != id || !outcomeSatisfied(accepted) {
			return nil, errors.Join(err, errors.New("selected iteration checkpoint no longer proves its outcome"))
		}
		if accepted.LiveCheck == "ci" {
			evidence := value.Obj(accepted.Report["ci"])
			if !value.Text(evidence["head"]) || evidence["result"] != "success" {
				return nil, errors.New("selected CI checkpoint lacks accepted current check evidence")
			}
			ciEvidence = append(ciEvidence, evidence)
		}
		uses = mergeIntegrationUses(uses, accepted.Integrations)
		consumed := value.Obj(row["consumed"])
		if key := value.String(consumed["managed_key"]); key != "" {
			if err = r.Effects.ValidateOriginal(key, value.Obj(row["native_result"]), value.String(consumed["completion_contract"])); err != nil {
				return nil, err
			}
		} else if consumed["native_receipt_required"] == true {
			if _, err = tasks.ValidateNativeReceipt(ctx, r.Locations, id, accepted.NativeEvidence); err != nil {
				return nil, err
			}
		}
		if ref := value.Obj(accepted.Report["finalizer_completion"]); value.Obj(ref["proof"]) != nil {
			// The accepted producer/verifier are validated above from their
			// immutable checkpoints. Current consumers are checked by the
			// readiness projection, outside any semantic workflow execution.
			if !value.Equal(ref["version"], 1) {
				return nil, errors.New("unrecognized original selected finalizer proof")
			}
		}
		if ref := value.Obj(value.Obj(accepted.Report["validation"])["execution_receipt"]); ref != nil {
			if err = r.Effects.ValidateProjectExecutionReference(ctx, id, ref); err != nil {
				return nil, err
			}
		}
	}
	if err = checkIntegrationProofs(ctx, r.Engine.Integrations, uses); err != nil {
		return nil, err
	}
	return ciEvidence, nil
}
