package workflow

import (
	"context"
	"errors"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/gitstate"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Validate before commit so a failed candidate cannot reach the remote as an
// ancestor of a later successful repair. Preserve the exact source snapshot and
// original validation receipts through leased push and uncertain recovery.
func (r *Runtime) validateBeforeFixPublication(ctx context.Context, request Request, record value.Map) (value.Map, error) {
	ciMode, err := r.developmentCIRound(ctx, request)
	if err != nil || ciMode {
		return nil, err
	}
	ignored, err := tasks.Git(ctx, r.Directory, "--no-replace-objects", "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil || len(ignored) != 0 {
		return nil, errors.Join(err, errors.New("ignored files prevent exact local candidate validation"))
	}
	before, err := sourceEffectTree(ctx, r.Directory)
	if err != nil {
		return nil, err
	}
	digest := value.MustDigest(before)
	validation, _, validationErr := r.validateFixRepair(ctx, request)
	after, err := sourceEffectTree(ctx, r.Directory)
	if err != nil || value.MustDigest(after) != digest {
		return nil, errors.Join(validationErr, err, errors.New("local candidate changed during validation"))
	}
	if validationErr != nil && len(fixFindings(validation)) == 0 {
		return nil, validationErr
	}
	if validationErr != nil && value.Text(record["operation"]) {
		// An earlier version may already have prepared this commit without
		// the full local check set. Keep that operation blocked so a later
		// repair cannot publish its failed candidate as an ancestor.
		return nil, errors.Join(validationErr, errors.New("prepared local publication failed current validation"))
	}
	refs, err := r.localValidationReferences(ctx, validation)
	if err != nil {
		return nil, errors.Join(validationErr, err)
	}
	proof := value.Map{"version": 1, "source": digest, "checkpoints": refs}
	fields := value.Map{"local_validation": proof}
	if validationErr != nil {
		fields["phase"] = "validation-failed"
	}
	if err = updateFixRepair(ctx, request, record, fields); err != nil {
		return nil, errors.Join(validationErr, err)
	}
	if validationErr != nil {
		return nil, &localCandidateFailure{validation, validationErr}
	}
	return proof, nil
}

func (r *Runtime) localValidationReferences(ctx context.Context, out Outcome) (value.Map, error) {
	refs := value.Map{}
	children, ok := out.Report["tasks"].([]Outcome)
	if !ok || len(children) == 0 {
		return nil, errors.New("local candidate validation lacks selected results")
	}
	err := r.Engine.Lifecycle.InspectPolicies(ctx, func(control value.Map) error {
		rows := value.Obj(control["tasks"])
		for _, child := range children {
			row := value.Obj(rows[child.ID])
			if row["result"] == nil || row["state"] != "succeeded" && row["state"] != "blocked" {
				return errors.New("local candidate validation lacks an attributable terminal checkpoint")
			}
			refs[child.ID] = readinessCheckpointDigest(row)
		}
		return nil
	})
	return refs, err
}

func (r *Runtime) localValidationOutcomes(ctx context.Context, request Request, proof value.Map, success bool) ([]Outcome, error) {
	if !value.Equal(proof["version"], 1) || request.ValidationProfile == nil || value.Obj(proof["checkpoints"]) == nil {
		return nil, errors.New("local candidate lacks original validation evidence")
	}
	refs := value.Obj(proof["checkpoints"])
	calls, err := r.localFixValidationRequests(ctx, request)
	if err != nil {
		return nil, err
	}
	var all []Outcome
	var rows value.Map
	err = r.Engine.Lifecycle.InspectPolicies(ctx, func(control value.Map) error {
		rows = value.Clone(value.Obj(control["tasks"])).(value.Map)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, call := range calls {
		row := value.Obj(rows[call.ID])
		if refs[call.ID] != readinessCheckpointDigest(row) || row["state"] != "succeeded" && (success || row["state"] != "blocked") {
			return nil, errors.New("local candidate validation checkpoint changed")
		}
		capture, err := r.captureValidation(context.WithValue(ctx, integrationRepairKey{}, true), call)
		if err != nil || value.Obj(row["consumed"])["fingerprint"] != capture.Fingerprint {
			return nil, errors.Join(err, errors.New("local candidate validation inputs, tool, or profile changed"))
		}
		raw, err := r.Engine.Lifecycle.Outcome(row)
		if err != nil {
			return nil, err
		}
		var out Outcome
		if err = decodeOutcome(raw, &out); err != nil || out.ID != call.ID || outcomeSatisfied(out) != (row["state"] == "succeeded") {
			return nil, errors.Join(err, errors.New("local candidate validation outcome changed"))
		}
		ref := value.Obj(value.Obj(out.Report["validation"])["execution_receipt"])
		if ref == nil {
			return nil, errors.New("local candidate validation requires its actual process receipt")
		}
		if err = r.Effects.ValidateProjectExecutionReference(ctx, call.ID, ref); err != nil {
			return nil, err
		}
		all = append(all, out)
		if !out.Complete {
			all[len(all)-1].validationFailure = true
			break
		}
	}
	if len(all) != len(refs) {
		return nil, errors.New("local candidate validation receipt count changed")
	}
	return all, nil
}

func (r *Runtime) requireLocalFixPublication(ctx context.Context, request Request, head string, proof value.Map) error {
	actual, err := gitstate.Resolve(ctx, r.Directory, "HEAD", "commit")
	if err != nil || actual != head {
		return errors.Join(err, errors.New("local published candidate head changed"))
	}
	if _, err = cleanCandidateTree(ctx, r.Directory, head, true); err != nil {
		return err
	}
	before, err := sourceEffectTree(ctx, r.Directory)
	if err != nil || value.MustDigest(before) != proof["source"] {
		return errors.Join(err, errors.New("local validated source differs from the planned publication"))
	}
	_, err = r.localValidationOutcomes(ctx, request, proof, true)
	return err
}

func (r *Runtime) retainedLocalCandidateFailure(ctx context.Context, request Request) (*localCandidateFailure, error) {
	before, err := sourceEffectTree(ctx, r.Directory)
	if err != nil {
		return nil, err
	}
	digest := value.MustDigest(before)
	var record value.Map
	err = request.development.Control.InspectPolicies(ctx, func(control value.Map) error {
		for _, raw := range value.Obj(value.Obj(control["go_fix_repairs"])["rounds"]) {
			row := value.Obj(raw)
			proof := value.Obj(row["local_validation"])
			if row["phase"] == "validation-failed" && strings.HasPrefix(value.String(row["task"]), request.ID+"/fix-repair/") && proof["source"] == digest {
				if record != nil {
					return errors.New("ambiguous retained local failure for the active candidate")
				}
				record = value.Clone(row).(value.Map)
			}
		}
		return nil
	})
	if err != nil || record == nil {
		return nil, err
	}
	candidate := request
	candidate.ID = value.String(record["task"])
	all, err := r.localValidationOutcomes(ctx, candidate, value.Obj(record["local_validation"]), false)
	if err != nil {
		return nil, err
	}
	out := aggregate(candidate.ID+"/cycle-validation", all)
	if len(fixFindings(out)) == 0 {
		return nil, errors.New("retained local validation failure lacks an executed failed check")
	}
	return &localCandidateFailure{out, errors.New("local candidate validation failed")}, nil
}
