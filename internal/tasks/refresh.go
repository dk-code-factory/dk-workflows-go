package tasks

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ValidateRefresh admits changed semantic evidence only after terminal primary
// execution. Governing assignment, execution controls and unresolved effects stay
// binding; explicit retry supplies authorization, never evidence of termination.
func (s *Store) ValidateRefresh(c Capture, cycle string) error {
	m, err := s.Read()
	if err != nil {
		return err
	}
	entry := value.Obj(value.Obj(m["entries"])[c.Key])
	return s.validateRefresh(m, entry, c, cycle)
}

var ErrRefreshCycle = errors.New("changed review inputs require a new refresh cycle")

func (s *Store) validateRefresh(m, entry value.Map, c Capture, cycle string) error {
	if !c.Cacheable || entry == nil || entry["claim"] != nil || entry["invalidated"] != nil || entry["checklist"] != nil || entry["go_reviewer_phase"] != nil {
		return errors.New("refresh requires resolved current semantic work")
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return err
	}
	if saved["status"] != "complete" || saved["cacheable"] != true || saved["fingerprint"] == c.Fingerprint {
		return errors.New("refresh requires a changed, fully captured terminal primary")
	}
	old := Capture{Key: c.Key, Subject: s.Subject, Components: value.Obj(entry["components"]), Fingerprint: value.String(saved["fingerprint"])}
	if value.MustDigest(old.Components) != old.Fingerprint {
		return errors.New("damaged original refresh capture")
	}
	if problem := s.savedNativeDiagnostic(old, saved); problem != nil {
		return errors.New("invalid original native refresh evidence")
	}
	checks, err := s.completion(entry)
	if err != nil {
		return err
	}
	if checks != nil && checks["outcome"] != "complete" && checks["outcome"] != "pending" && checks["outcome"] != "failed" {
		return errors.New("unresolved completion effects block refresh")
	}
	if checks != nil && !value.Equal(checks["contract"], c.Checklist) {
		return errors.New("a changed completion contract cannot authorize primary reassessment")
	}
	a, err := s.CapturedAssignment(old)
	if err != nil {
		return err
	}
	b, err := s.CapturedAssignment(c)
	if err != nil {
		return err
	}
	for _, snapshot := range []value.Map{a, b} {
		delete(snapshot, "source_files")
		delete(snapshot, "source_routes")
		request := value.Obj(snapshot["request"])
		delete(request, "inputs")
	}
	if !value.Equal(a, b) {
		return errors.New("refresh cannot change governing assignment, options, behavior or runtime controls")
	}
	oldComponents, newComponents := value.Clone(old.Components).(value.Map), value.Clone(c.Components).(value.Map)
	for _, components := range []value.Map{oldComponents, newComponents} {
		delete(components, "inputs")
		// Revision movement refreshes the evidence an external reviewer
		// consumes. The original PR and execution registration still govern it.
		source := value.Obj(value.Obj(components["go_external_review"])["source"])
		delete(source, "head")
		delete(source, "base")
		delete(source, "target")
	}
	if !value.Equal(oldComponents, newComponents) {
		return errors.New("refresh governing capture changed")
	}
	// A retry may join its retained refresh cycle; movement of an already
	// assigned task requires the controller to reserve a new shared cycle.
	runs, err := s.budgetRuns(m)
	if err != nil {
		return err
	}
	for _, raw := range runs {
		state := value.Obj(raw)
		group := value.Obj(value.Obj(state["review_tasks"])[cycle])
		if prior, ok := group[c.Key]; ok && prior != c.Fingerprint {
			return ErrRefreshCycle
		}
	}
	return nil
}
func (s *Store) retainCapture(c Capture) (value.Map, error) {
	raw, err := value.Canonical(c.Components)
	if err != nil {
		return nil, err
	}
	if value.Hash(raw) != c.Fingerprint {
		return nil, errors.New("capture fingerprint differs from immutable bytes")
	}
	ref := value.Map{"file": "capture-" + c.Fingerprint + ".json", "hash": c.Fingerprint}
	path := filepath.Join(s.Root, "inputs", value.String(ref["file"]))
	if old, err := os.ReadFile(path); err == nil {
		if value.Hash(old) != c.Fingerprint {
			return nil, errors.New("damaged original capture history")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	} else if err = storage.Atomic(path, raw); err != nil {
		return nil, err
	}
	return ref, nil
}
func (s *Store) captureReference(ref value.Map, fingerprint string) (value.Map, error) {
	if !workflowHash.MatchString(fingerprint) || ref["hash"] != fingerprint || ref["file"] != "capture-"+fingerprint+".json" {
		return nil, errors.New("damaged immutable capture reference")
	}
	raw, err := os.ReadFile(filepath.Join(s.Root, "inputs", value.String(ref["file"])))
	if err != nil {
		return nil, err
	}
	if value.Hash(raw) != fingerprint {
		return nil, errors.New("damaged original capture bytes")
	}
	return value.Object(raw)
}
func (s *Store) retainAcceptance(entry value.Map) error {
	attempts := value.List(entry["attempts"])
	if len(attempts) == 0 || entry["result"] == nil {
		return nil
	}
	last := value.Obj(attempts[len(attempts)-1])
	saved, err := s.Saved(entry)
	if err != nil {
		return err
	}
	components := value.Obj(entry["components"])
	capture, err := s.retainCapture(Capture{Components: components, Fingerprint: value.String(saved["fingerprint"])})
	if err != nil {
		return err
	}
	last["capture"] = capture
	if entry["go_completion"] != nil {
		artifact := value.Map{"schema": 1, "key": entry["key"], "capture": capture, "result": entry["result"], "go_completion": entry["go_completion"]}
		hash := value.MustDigest(artifact)
		ref := value.Map{"file": "acceptance-" + hash + ".json", "hash": hash}
		path := filepath.Join(s.Root, "results", value.String(ref["file"]))
		if old, err := storage.Read(path); err == nil {
			if !value.Equal(old, artifact) {
				return errors.New("immutable acceptance history collision")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		} else if err = storage.Write(path, artifact); err != nil {
			return err
		}
		last["acceptance"] = ref
	}
	return nil
}

// verifiedReadHistoryChecks lives only in Read's current entry validation. Its
// hashes are collected after complete historical validation and consumed once
// by that entry's current completion. It never certifies current evidence.
type verifiedReadHistoryChecks struct {
	hashes map[string]bool
}

func (h *verifiedReadHistoryChecks) add(checks []any) {
	for _, raw := range checks {
		if h.hashes == nil {
			h.hashes = map[string]bool{}
		}
		h.hashes[value.String(value.Obj(raw)["hash"])] = true
	}
}

func (h *verifiedReadHistoryChecks) withCurrent(checks []any) int {
	if len(checks) == 0 {
		return len(h.hashes)
	}
	seen := h.hashes
	if seen == nil {
		seen = map[string]bool{}
	}
	for _, raw := range checks {
		seen[value.String(value.Obj(raw)["hash"])] = true
	}
	return len(seen)
}

func (s *Store) validateAttemptHistory(entry, attempt value.Map) error {
	return s.validateAttemptHistoryForRead(entry, attempt, nil)
}

// Only Read supplies a collector, immediately before the same entry's current
// completion. Ordinary callers always validate without retaining accounting.
func (s *Store) validateAttemptHistoryForRead(entry, attempt value.Map, history *verifiedReadHistoryChecks) error {
	if ref := value.Obj(attempt["capture"]); attempt["capture"] != nil {
		if _, err := s.captureReference(ref, value.String(attempt["fingerprint"])); err != nil {
			return err
		}
	}
	if raw, exists := attempt["acceptance"]; exists {
		ref := value.Obj(raw)
		hash := value.String(ref["hash"])
		if !workflowHash.MatchString(hash) || ref["file"] != "acceptance-"+hash+".json" {
			return errors.New("damaged acceptance history reference")
		}
		artifact, err := storage.Read(filepath.Join(s.Root, "results", value.String(ref["file"])))
		if err != nil {
			return err
		}
		if !value.Equal(artifact["schema"], 1) || len(artifact) != 5 || value.MustDigest(artifact) != hash || artifact["key"] != entry["key"] {
			return errors.New("unsupported or damaged acceptance history")
		}
		components, err := s.captureReference(value.Obj(artifact["capture"]), value.String(attempt["fingerprint"]))
		if err != nil {
			return err
		}
		historical := value.Map{"key": entry["key"], "components": components, "result": artifact["result"], "go_completion": artifact["go_completion"]}
		completion, err := s.completion(historical)
		if err != nil {
			return err
		}
		if history != nil {
			history.add(value.List(completion["checks"]))
		}
	}
	return nil
}

// completionUsage keeps submitted checks charged when relevant source movement
// replaces a resolved primary. Artifacts from old primaries do not prove current
// completion, but their native spending cannot be renewed by reassessment.
func (s *Store) completionUsage(entry value.Map, checks []any) (int, error) {
	seen := map[string]bool{}
	add := func(refs []any) {
		for _, raw := range refs {
			seen[value.String(value.Obj(raw)["hash"])] = true
		}
	}
	add(checks)
	for _, raw := range value.List(entry["attempts"]) {
		attempt := value.Obj(raw)
		if ref := value.Obj(attempt["acceptance"]); ref != nil {
			if err := s.validateAttemptHistory(entry, attempt); err != nil {
				return 0, err
			}
			artifact, err := storage.Read(filepath.Join(s.Root, "results", value.String(ref["file"])))
			if err != nil {
				return 0, err
			}
			add(value.List(value.Obj(artifact["go_completion"])["checks"]))
		}
	}
	return len(seen), nil
}

// RefreshCycle retains one shared cycle identity across sessions and admission
// gaps. Only an explicitly retrying controller can allocate/advance it.
func (w *Workflow) RefreshCycle(ctx context.Context, previous string) (string, error) {
	var cycle string
	err := w.transaction(ctx, func(m value.Map) error {
		if m["state"] != "running" || !Continued(ctx).Retry {
			return errors.New("refresh requires explicit continuation authorization")
		}
		current := value.String(m["refresh_cycle"])
		if current != "" && !workflowID.MatchString(current) {
			return errors.New("damaged retained refresh identity")
		}
		if current == "" || previous != "" && current == previous {
			current = ID()
			m["refresh_cycle"] = current
		}
		cycle = current
		return nil
	})
	return cycle, err
}

// BeginRefresh retains the prior outcome and accepted authorization before any
// new native claim. Unknown effects are reconciled by Store before this call.
func (w *Workflow) BeginRefresh(ctx context.Context, id, identity string, prior, consumed, before value.Map, cycle string, retryLimit int) error {
	return w.transaction(ctx, func(m value.Map) error {
		row := value.Obj(value.Obj(m["tasks"])[id])
		if m["state"] != "running" || !Continued(ctx).Retry || row == nil || row["identity"] != identity || !value.Equal(row, prior) {
			return errors.New("refresh checkpoint or authorization changed")
		}
		if row["state"] != "succeeded" && row["state"] != "blocked" && row["state"] != "running" && row["state"] != "interrupted" {
			return errors.New("invalid refresh transition")
		}
		if value.Equal(row["consumed"], consumed) {
			return errors.New("refresh requires changed consumed semantic evidence")
		}
		retries := value.Int(row["retries"])
		if retryLimit >= 0 {
			if prior, ok := row["retry_limit"]; ok && value.Int(prior) < retryLimit {
				retryLimit = value.Int(prior)
			}
			if retries >= retryLimit {
				return errors.New("task retry allowance exhausted")
			}
			retries++
		}
		attempts := append(value.List(row["attempts"]), value.Map{"state": row["state"], "result": row["result"], "native_result": row["native_result"], "consumed": row["consumed"]})
		next := value.Map{"identity": identity, "state": "running", "retries": retries, "attempts": attempts, "consumed": consumed, "native_before": before, "authorization": value.Map{"retry": true, "recover": "", "refresh_cycle": cycle}}
		if retryLimit >= 0 {
			next["retry_limit"] = retryLimit
		}
		value.Obj(m["tasks"])[id] = next
		return nil
	})
}
