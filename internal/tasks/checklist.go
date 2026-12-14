package tasks

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// CompletionChecklist is controller-owned. Changing it requires completion-only
// checking, never a new primary analysis or a reset of native allowances.
func CompletionChecklist() value.Map {
	items := []any{}
	for _, pair := range [][2]string{{"scope", "Cover the supplied assignment and its selected scope."}, {"evidence", "Support conclusions with applicable source or result references."}, {"validation", "Perform assigned validation and report its limits."}, {"deliverables", "Supply every assigned deliverable and unresolved disposition."}} {
		items = append(items, value.Map{"id": pair[0], "text": pair[1]})
	}
	return value.Map{"schema": 1, "required": true, "max_checks": 3, "items": items}
}
func ValidateChecklistContract(c value.Map) error {
	if !value.Equal(c["schema"], 1) || c["required"] != true || len(c) != 4 || !value.Equal(c["max_checks"], value.Int(c["max_checks"])) || value.Int(c["max_checks"]) < 1 || value.Int(c["max_checks"]) > 3 || len(value.List(c["items"])) < 4 {
		return errors.New("unsupported or damaged required completion contract")
	}
	seen := map[string]bool{}
	for _, raw := range value.List(c["items"]) {
		item := value.Obj(raw)
		id := value.String(item["id"])
		if !value.Text(id) || seen[id] || !value.Text(item["text"]) || len(item) != 2 {
			return errors.New("damaged completion checklist item")
		}
		seen[id] = true
	}
	for _, id := range []string{"scope", "evidence", "validation", "deliverables"} {
		if !seen[id] {
			return errors.New("missing built-in completion item")
		}
	}
	return nil
}

// ValidateChecklistReport validates semantic attestations only. Native receipts,
// governing-input freshness and external readiness remain independent gates.
func ValidateChecklistReport(c, report value.Map) error {
	if err := ValidateChecklistContract(c); err != nil {
		return err
	}
	items, ok := report["checklist"].([]any)
	if !ok {
		return errors.New("required completion checklist missing")
	}
	expected := map[string]bool{}
	for _, raw := range value.List(c["items"]) {
		expected[value.String(value.Obj(raw)["id"])] = true
	}
	all := true
	for _, raw := range items {
		item := value.Obj(raw)
		id := value.String(item["id"])
		if !expected[id] {
			return errors.New("unknown or duplicate completion item")
		}
		delete(expected, id)
		switch item["status"] {
		case "completed":
			evidence := value.List(item["evidence"])
			if len(evidence) == 0 {
				return errors.New("completed item lacks evidence")
			}
			for _, ref := range evidence {
				if !value.Text(ref) {
					return errors.New("invalid completion evidence reference")
				}
			}
		case "unfinished":
			all = false
			if !value.Text(item["reason"]) {
				return errors.New("unfinished item lacks reason")
			}
		default:
			return errors.New("unsupported completion item status")
		}
	}
	if len(expected) != 0 {
		return errors.New("required completion item missing")
	}
	if report["complete"] != all {
		return errors.New("completion report disagrees with checklist")
	}
	if !all {
		return errors.New("required completion items unfinished")
	}
	return nil
}
func (s *Store) completion(entry value.Map) (value.Map, error) {
	raw, exists := entry["go_completion"]
	if !exists {
		return nil, nil
	}
	c := value.Obj(raw)
	if c == nil || !value.Equal(c["schema"], 1) {
		return nil, errors.New("unsupported or damaged completion state")
	}
	if err := ValidateChecklistContract(value.Obj(c["contract"])); err != nil {
		return nil, err
	}
	if c["fingerprint"] != value.Obj(entry["result"])["fingerprint"] || c["primary"] != value.Obj(entry["result"])["hash"] || !value.Text(c["claim"]) {
		return nil, errors.New("completion evidence does not bind original result")
	}
	checks, ok := c["checks"].([]any)
	if !ok || len(checks) > value.Int(value.Obj(c["contract"])["max_checks"]) {
		return nil, errors.New("damaged completion allowance")
	}
	for _, raw := range checks {
		ref := value.Obj(raw)
		hash := value.String(ref["hash"])
		if !workflowHash.MatchString(hash) || ref["file"] != hash+".json" {
			return nil, errors.New("damaged completion response reference")
		}
		saved, err := storage.Read(filepath.Join(s.Root, "results", hash+".json"))
		if err != nil {
			return nil, err
		}
		original, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
		if err != nil || value.MustDigest(saved) != hash || saved["primary"] != c["primary"] || saved["claim"] != c["claim"] || saved["original_sha256"] != value.Hash(original) || !completionReceipt(saved, original) {
			return nil, errors.New("damaged original completion evidence")
		}
	}
	if raw, exists := c["stopped_result"]; exists {
		ref := value.Obj(raw)
		hash := value.String(ref["hash"])
		if !workflowHash.MatchString(hash) || ref["file"] != hash+".json" {
			return nil, errors.New("damaged interrupted completion reference")
		}
		saved, err := storage.Read(filepath.Join(s.Root, "results", hash+".json"))
		if err != nil {
			return nil, err
		}
		original, err := base64.StdEncoding.Strict().DecodeString(value.String(saved["original"]))
		if err != nil || value.MustDigest(saved) != hash || saved["primary"] != c["primary"] || saved["claim"] != c["claim"] || saved["round"] != c["round"] || saved["original_sha256"] != value.Hash(original) {
			return nil, errors.New("damaged interrupted completion original")
		}
	}
	switch c["outcome"] {
	case "complete":
		var report value.Map
		if len(checks) == 0 {
			saved, err := s.Saved(entry)
			if err != nil {
				return nil, err
			}
			report = value.Obj(saved["normalized"])
		} else {
			saved, err := storage.Read(filepath.Join(s.Root, "results", value.String(value.Obj(checks[len(checks)-1])["file"])))
			if err != nil {
				return nil, err
			}
			report = value.Obj(saved["report"])
		}
		if err := ValidateChecklistReport(value.Obj(c["contract"]), report); err != nil {
			return nil, err
		}
	case "pending", "running", "failed", "interrupted", "uncertain":
		if c["outcome"] != "failed" && (!workflowID.MatchString(value.String(c["round"])) || len(checks) >= value.Int(value.Obj(c["contract"])["max_checks"])) {
			return nil, errors.New("damaged pending completion round")
		}
	default:
		return nil, errors.New("unsupported completion disposition")
	}
	return c, nil
}
func completionReceipt(saved value.Map, original []byte) bool {
	receipt := value.Obj(saved["receipt"])
	return value.Text(receipt["taskId"]) && value.Obj(receipt["cost"])["status"] == "completed" && receipt["text"] == string(original)
}
func (s *Store) Completion(key string) (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	return s.completion(value.Obj(value.Obj(m["entries"])[key]))
}
func (s *Store) BeginCompletion(ctx context.Context, c Capture) (value.Map, error) {
	var result value.Map
	err := s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		saved, err := s.Saved(entry)
		if err != nil {
			return err
		}
		if entry["claim"] != nil || saved["status"] != "complete" || saved["fingerprint"] != c.Fingerprint {
			return errors.New("completion requires unchanged terminal primary evidence")
		}
		if problem := savedNativeDiagnostic(c, saved); problem != nil {
			return fmt.Errorf("invalid primary native evidence: %s", problem["code"])
		}
		state, err := s.completion(entry)
		if err != nil {
			return err
		}
		if state == nil || !value.Equal(state["contract"], c.Checklist) || state["outcome"] != "pending" {
			return errors.New("completion requires reconciliation or exhausted its checks; primary work cannot replay")
		}
		state["outcome"] = "running"
		result = value.Clone(state).(value.Map)
		result["primary_report"] = saved["normalized"]
		return nil
	})
	return result, err
}
func (s *Store) FinishCompletion(ctx context.Context, c Capture, round string, original []byte, report, receipt value.Map) (bool, error) {
	accepted := false
	err := s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		state, err := s.completion(entry)
		if err != nil {
			return err
		}
		if state == nil || state["outcome"] != "running" || state["round"] != round || state["fingerprint"] != c.Fingerprint || !value.Equal(state["contract"], c.Checklist) {
			return errors.New("completion ownership or applicable evidence changed")
		}
		artifact := value.Map{"schema": 1, "primary": state["primary"], "claim": state["claim"], "round": round, "original": base64.StdEncoding.EncodeToString(original), "original_sha256": value.Hash(original), "report": report, "receipt": receipt}
		if !completionReceipt(artifact, original) {
			return errors.New("completion has no valid terminal native receipt; reconcile uncertain check")
		}
		// Normalized evidence must be the native output, never a caller's replacement.
		parsed, err := completionObject(original)
		if err != nil || !value.Equal(parsed, report) {
			return errors.New("completion report differs from original native bytes")
		}
		hash := value.MustDigest(artifact)
		path := filepath.Join(s.Root, "results", hash+".json")
		if old, err := storage.Read(path); err == nil {
			if !value.Equal(old, artifact) {
				return errors.New("immutable completion collision")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		} else if err = storage.Write(path, artifact); err != nil {
			return err
		}
		checks := append(value.List(state["checks"]), value.Map{"hash": hash, "file": hash + ".json"})
		state["checks"] = checks
		accepted = ValidateChecklistReport(c.Checklist, report) == nil
		state["outcome"] = "complete"
		delete(state, "round")
		if !accepted {
			state["outcome"] = "failed"
			if len(checks) < value.Int(c.Checklist["max_checks"]) {
				state["outcome"] = "pending"
				state["round"] = ID()
			}
		}
		return nil
	})
	return accepted, err
}

func completionObject(original []byte) (value.Map, error) {
	s := strings.TrimSpace(string(original))
	if strings.HasPrefix(s, "```json\n") && strings.HasSuffix(s, "\n```") {
		s = strings.TrimSuffix(strings.TrimPrefix(s, "```json\n"), "\n```")
	}
	return value.Object([]byte(s))
}

// StopCompletion distinguishes a stopped check from an uncertain accepted
// native launch. Neither disposition authorizes replay or renews its allowance.
func (s *Store) StopCompletion(ctx context.Context, c Capture, round string, accepted bool, original []byte, receipt value.Map) error {
	return s.transaction(ctx, func(m value.Map) error {
		entry := value.Obj(value.Obj(m["entries"])[c.Key])
		state, err := s.completion(entry)
		if err != nil {
			return err
		}
		if state == nil || state["outcome"] != "running" || state["round"] != round || state["fingerprint"] != c.Fingerprint {
			return errors.New("stopped completion ownership changed")
		}
		if len(original) > 0 || receipt != nil {
			artifact := value.Map{"schema": 1, "primary": state["primary"], "claim": state["claim"], "round": round, "original": base64.StdEncoding.EncodeToString(original), "original_sha256": value.Hash(original), "receipt": receipt}
			hash := value.MustDigest(artifact)
			path := filepath.Join(s.Root, "results", hash+".json")
			if old, err := storage.Read(path); err == nil {
				if !value.Equal(old, artifact) {
					return errors.New("immutable interrupted completion collision")
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			} else if err = storage.Write(path, artifact); err != nil {
				return err
			}
			state["stopped_result"] = value.Map{"hash": hash, "file": hash + ".json"}
		}
		state["outcome"] = "interrupted"
		if accepted {
			state["outcome"] = "uncertain"
		}
		return nil
	})
}
