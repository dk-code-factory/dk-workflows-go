package workflow

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/plugin"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type readinessValidationKey struct{}

type readinessValidationCorrection struct {
	digest      string
	event       string
	node        string
	actor       int
	checkpoints value.Map
}

// A verified re-draft can require a fresh local test on an otherwise identical
// candidate. Only its immediately preceding ready operation names the old
// validation checkpoints this correction is allowed to replace.
func (r *Runtime) readinessValidationContext(ctx context.Context, request Request, original plugin.Input, pin github.LifecyclePin) (context.Context, error) {
	if !managesReadiness(original) || request.ValidationProfile == nil || original.SelectedValidation == nil ||
		request.ValidationProfile.BroadLocation != "local" || original.SelectedValidation.BroadLocation != "local" {
		return ctx, nil
	}
	journal, err := publication.New(r.Locations, r.Directory)
	if err != nil {
		return ctx, err
	}
	operations, err := journal.Operations(r.PR)
	if err != nil {
		return ctx, err
	}
	authority := value.MustDigest(original.Development)
	ready := map[string]value.Map{}
	var corrections []value.Map
	for _, op := range operations {
		intent := value.Obj(op["request"])
		approved := value.Obj(intent["approved"])
		effect := value.Obj(op["receipt"])
		if op["status"] != "verified" || approved["request"] != request.ID || approved["authority"] != authority ||
			effect["head"] != pin.Pull.Head || effect["base"] != pin.Pull.Base || effect["target"] != pin.Pull.BaseTip {
			continue
		}
		switch intent["kind"] {
		case publication.MarkReady:
			ready[value.String(op["operation_id"])] = op
		case publication.ConvertToDraft:
			corrections = append(corrections, op)
		}
	}
	if len(corrections) == 0 {
		return ctx, nil
	}
	state, err := github.ObserveDraftState(ctx, r.API, pin.Pull)
	if err != nil {
		return ctx, err
	}
	current := publication.DraftExpected(pin, state)
	var correction *readinessValidationCorrection
	for _, op := range corrections {
		intent := value.Obj(op["request"])
		approved := value.Obj(intent["approved"])
		effect := value.Obj(op["receipt"])
		expected := value.Obj(intent["expected"])
		if effect["event"] != state.Latest().ID || effect["node"] != state.Node || effect["draft"] != true ||
			!value.Equal(current, value.Merge(expected, value.Map{"draft": true, "event": effect["event"]})) {
			continue
		}
		prior := ready[value.String(approved["prior_operation"])]
		if prior == nil {
			// A correction after ref movement follows ordinary source freshness.
			continue
		}
		priorEffect := value.Obj(prior["receipt"])
		priorApproved := value.Obj(value.Obj(prior["request"])["approved"])
		previousEvent := value.String(approved["prior_event"])
		if previousEvent == "" || priorEffect["event"] != previousEvent || expected["event"] != previousEvent ||
			priorEffect["node"] != state.Node || priorEffect["draft"] != false {
			return ctx, errors.New("local validation correction lost its original ready event")
		}
		if _, err := state.TransitionAfter(previousEvent, value.Int(expected["actor"]), true); err != nil {
			return ctx, err
		}
		checkpoints := value.Obj(priorApproved["checkpoints"])
		if len(checkpoints) == 0 || correction != nil {
			return ctx, errors.New("local validation correction lacks unique original checkpoints")
		}
		correction = &readinessValidationCorrection{
			digest: value.MustDigest(value.Map{"operation": op["operation_id"], "request": op["request_hash"], "event": effect["event"]}),
			event:  state.Latest().ID, node: state.Node, actor: state.Viewer, checkpoints: checkpoints,
		}
	}
	if correction != nil {
		ctx = context.WithValue(ctx, readinessValidationKey{}, correction)
	}
	return ctx, nil
}

func correctedValidationCheckpoint(ctx context.Context, id string, prior value.Map, fingerprint string) (string, bool) {
	correction, _ := ctx.Value(readinessValidationKey{}).(*readinessValidationCorrection)
	previous := value.Obj(prior["consumed"])
	if correction == nil || previous["fingerprint"] != fingerprint || !value.Text(correction.checkpoints[id]) {
		return "", false
	}
	original := correction.checkpoints[id]
	if prior["state"] == "succeeded" && readinessCheckpointDigest(prior) == original {
		return correction.digest, true
	}
	if previous["readiness_correction"] == correction.digest {
		for _, raw := range value.List(prior["attempts"]) {
			attempt := value.Obj(raw)
			if attempt["state"] == "succeeded" && readinessCheckpointDigest(attempt) == original {
				return correction.digest, false
			}
		}
	}
	return "", false
}
