package tasks

import (
	"context"
	"errors"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func hookKey(phase value.Map) (string, error) {
	occurrence := value.Obj(phase["occurrence"])
	if len(phase) != 2 || !value.Text(occurrence["run"]) || value.List(phase["hooks"]) == nil {
		return "", errors.New("hook phase requires its run, occurrence and hook list")
	}
	return value.MustDigest(occurrence), nil
}

func validateHooks(m value.Map) error {
	raw, ok := m["hook_phases"]
	phases := value.Obj(raw)
	if ok && phases == nil {
		return errors.New("damaged hook phases")
	}
	for key, row := range phases {
		if want, err := hookKey(value.Obj(row)); err != nil || want != key {
			return errors.New("damaged hook occurrence")
		}
	}
	for _, raw := range value.Obj(m["entries"]) {
		entry := value.Obj(raw)
		for _, attempt := range value.List(entry["attempts"]) {
			if key := value.Obj(attempt)["hook_phase"]; key != nil && phases[value.String(key)] == nil {
				return errors.New("missing retained hook phase")
			}
		}
		claim := value.Obj(entry["claim"])
		if key := claim["hook_phase"]; key != nil && value.MustDigest(phases[value.String(key)]) != claim["hook_snapshot"] {
			return errors.New("active hook snapshot changed")
		}
	}
	return nil
}

func matchHook(occurrence, position value.Map) bool {
	for k, v := range occurrence {
		if !value.Equal(position[k], v) {
			return false
		}
	}
	return true
}

func bindHook(m value.Map, c Capture, o StartOptions) error {
	phase := c.HookPhase
	position := value.Obj(value.Obj(c.Components["options"])["cycle_hook"])
	if phase == nil && position == nil {
		return nil
	}
	key, err := hookKey(phase)
	if err != nil {
		return err
	}
	occurrence := value.Obj(phase["occurrence"])
	if occurrence["run"] != o.Run || o.Cycle != "" || o.Retry || o.CIRepair || o.CIRerun || o.Refresh {
		return errors.New("hook requires its original run without review or CI budget flags")
	}
	if position != nil {
		index := value.Int(position["index"])
		if !matchHook(occurrence, position) || !value.Equal(position["index"], index) || index < 0 || index >= len(value.List(phase["hooks"])) {
			return errors.New("hook position does not match phase")
		}
	}
	phases := value.Obj(m["hook_phases"])
	if prior, ok := phases[key]; ok {
		if !value.Equal(prior, phase) {
			return errors.New("hook list changed; reconcile the original phase")
		}
		return nil
	}
	if o.ReuseOnly {
		return ErrReuseRequired
	}
	if phases == nil {
		phases = value.Map{}
		m["hook_phases"] = phases
	}
	phases[key] = value.Clone(phase)
	return nil
}

// ReconcileHooks replaces only the observed list, preserving completed positions.
func (s *Store) ReconcileHooks(ctx context.Context, phase value.Map, expected, reason string) (value.Map, error) {
	key, err := hookKey(phase)
	if err != nil {
		return nil, err
	}
	if !value.Text(reason) {
		return nil, errors.New("hook reconciliation reason required")
	}
	err = s.transaction(ctx, func(m value.Map) error {
		phases := value.Obj(m["hook_phases"])
		prior := value.Obj(phases[key])
		if prior == nil || value.MustDigest(prior) != expected {
			return errors.New("hook phase snapshot changed")
		}
		for _, raw := range value.Obj(m["entries"]) {
			entry := value.Obj(raw)
			claim := value.Obj(entry["claim"])
			options := value.Obj(value.Obj(entry["components"])["options"])
			if claim != nil && (claim["hook_phase"] == key || matchHook(value.Obj(phase["occurrence"]), value.Obj(options["cycle_hook"]))) {
				return errors.New("recover active hook claims before changing the list")
			}
		}
		phases[key] = value.Clone(phase)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return value.Map{"reconciled": true, "snapshot": value.MustDigest(phase)}, nil
}

// Invalidate retains the exact attempt and results. Controller-owned work
// must use the controller's own recovery protocol.
func (s *Store) Invalidate(ctx context.Context, keys []string, reason, recoverID string) error {
	if len(keys) == 0 || !value.Text(reason) {
		return errors.New("task keys and an invalidation reason required")
	}
	return s.transaction(ctx, func(m value.Map) error {
		now := float64(time.Now().UnixNano()) / 1e9
		seen := map[string]bool{}
		for _, key := range keys {
			entry := value.Obj(value.Obj(m["entries"])[key])
			if entry == nil || seen[key] {
				return errors.New("unknown or duplicate task key")
			}
			seen[key] = true
			components := value.Obj(entry["components"])
			resources := value.Obj(value.Obj(components["skill"])["resources"])
			claim := value.Obj(entry["claim"])
			activeHook := claim != nil && claim["hook_phase"] != nil && taskKind(value.Obj(entry["managed"])) == "hook"
			descriptor := value.Obj(entry["managed"])
			ordinary := descriptor != nil && taskKind(descriptor) == "task" && entry["checklist"] != nil
			if ordinary {
				options := value.Obj(components["options"])
				if options["publication"] != nil || value.Obj(options["execution"])["publication"] != nil || options["sdk_assignment"] != nil || options["alternatives"] != nil || options["assessed_alternatives"] != nil || claim["hook_phase"] != nil {
					return errors.New("controller-owned assignment requires managed recovery")
				}
			}
			managed := resources["go_runtime"] != nil || components["go_external_review"] != nil || entry["managed"] != nil && !activeHook && !ordinary
			checks := entry["checklist"] != nil && !activeHook && !ordinary || claim["go_checklist"] != nil || entry["go_completion"] != nil
			if managed || checks || fixStage(Capture{Components: components}) != "" || entry["go_source_edits"] != nil || entry["go_reviewer_phase"] != nil {
				return errors.New("controller-owned task requires managed recovery")
			}
			if claim != nil && claim["id"] != recoverID || claim == nil && recoverID != "" {
				return errors.New("recovery id must match the active claim")
			}
			if ordinary {
				if err := s.archiveOrdinaryChecklist(entry, claim, reason); err != nil {
					return err
				}
			}
			if claim == nil && entry["result"] != nil && entry["invalidated"] == nil {
				if err := s.retainAcceptance(entry); err != nil {
					return err
				}
			}
			if claim != nil {
				if err := s.validateStale(claim); err != nil {
					return err
				}
				attempts := value.List(entry["attempts"])
				last := value.Obj(attempts[len(attempts)-1])
				if activeHook {
					gate := value.Obj(entry["checklist"])
					if gate == nil || gate["fingerprint"] != claim["fingerprint"] || gate["outcome"] != nil || len(value.List(gate["rounds"])) > 0 {
						return errors.New("hook primary checklist changed")
					}
					last["checklist"] = gate
					delete(entry, "checklist")
				}
				last["status"], last["finished"], last["recovery"] = "interrupted", now, reason
				delete(entry, "claim")
			}
			entry["invalidated"] = value.Map{"at": now, "reason": reason}
			if ordinary {
				attempts := value.List(entry["attempts"])
				value.Obj(entry["invalidated"])["ordinary_attempt"] = value.MustDigest(attempts[len(attempts)-1])
				delete(entry, "checklist")
			}
		}
		return nil
	})
}

// Hook snapshots live outside the primary fingerprint so that a later
// position can change without repeating a completed earlier position.
func verifyHook(m, entry value.Map, c Capture) error {
	claim := value.Obj(entry["claim"])
	if c.HookPhase == nil && claim["hook_phase"] == nil && value.Obj(c.Components["options"])["cycle_hook"] == nil {
		return nil
	}
	key, err := hookKey(c.HookPhase)
	if err != nil || !value.Equal(value.Obj(m["hook_phases"])[key], c.HookPhase) || claim["hook_phase"] != nil && claim["hook_phase"] != key {
		return errors.New("hook assignment requires the original phase snapshot")
	}
	return nil
}

// archiveOrdinaryChecklist preserves a standalone task's original contract
// and responses on its own attempt before retiring the live gate.
func (s *Store) archiveOrdinaryChecklist(entry, claim value.Map, reason string) error {
	attempts := value.List(entry["attempts"])
	gate := value.Obj(entry["checklist"])
	contract := value.Obj(gate["contract"])
	components := value.Obj(entry["components"])
	if len(attempts) == 0 || gate["fingerprint"] != value.MustDigest(components) || checkManagedDefinition(entry, components, contract) != nil {
		return errors.New("original ordinary checklist required")
	}
	last := value.Obj(attempts[len(attempts)-1])
	if last["fingerprint"] != gate["fingerprint"] || last["capture"] == nil || s.validateAttemptHistory(entry, last) != nil {
		return errors.New("ordinary task capture changed")
	}
	if claim == nil {
		saved, err := s.Saved(entry)
		if err != nil {
			return err
		}
		if saved["claim"] != last["id"] || saved["fingerprint"] != gate["fingerprint"] || gate["result"] != value.Obj(entry["result"])["hash"] {
			return errors.New("ordinary result changed")
		}
		if saved["status"] == "complete" {
			if _, err := s.taskChecks(entry, saved); err != nil {
				return err
			}
		} else if !value.Equal(gate, freshTaskGate(Capture{Fingerprint: value.String(last["fingerprint"]), TaskContract: contract}, gate["result"])) {
			return errors.New("incomplete task checklist changed")
		}
	} else {
		if last["id"] != claim["id"] || last["status"] != "started" || !value.Equal(gate, freshTaskGate(Capture{Fingerprint: value.String(claim["fingerprint"]), TaskContract: contract}, value.Obj(entry["result"])["hash"])) {
			return errors.New("active ordinary claim changed")
		}
		last["checklist"] = gate
	}
	last["invalidation_reason"] = reason
	return nil
}
