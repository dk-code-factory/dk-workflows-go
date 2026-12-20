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
	if _, ok := report["findings"].([]any); !ok {
		return errors.New("completion report lacks findings array")
	}
	if _, ok := report["evidence"].([]any); !ok {
		return errors.New("completion report lacks evidence array")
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
	return s.completionWithVerifiedReadHistory(entry, nil)
}

// A nonnil history is supplied only by Read after validating every attempt of
// this entry. All standalone and mutating callers retain full history checks.
func (s *Store) completionWithVerifiedReadHistory(entry value.Map, history *verifiedReadHistoryChecks) (value.Map, error) {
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
	primary, err := s.Saved(entry)
	if err != nil {
		return nil, err
	}
	captureFingerprint := primary["fingerprint"]
	if active := value.Obj(entry["claim"]); active != nil {
		captureFingerprint = active["fingerprint"]
	}
	if c["claim"] != primary["claim"] || value.MustDigest(entry["components"]) != captureFingerprint {
		return nil, errors.New("completion claim or original capture changed")
	}
	checks, ok := c["checks"].([]any)
	var used int
	if history == nil {
		used, err = s.completionUsage(entry, checks)
	} else {
		used = history.withCurrent(checks)
	}
	if err != nil {
		return nil, err
	}
	if !ok || used > value.Int(value.Obj(c["contract"])["max_checks"]) {
		return nil, errors.New("damaged completion allowance")
	}
	var lastCheckReport value.Map
	rounds := map[string]bool{}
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
		round := value.String(saved["round"])
		failed := value.Equal(saved["schema"], 2) && saved["disposition"] == "failed" && saved["report"] == nil
		if err != nil || value.MustDigest(saved) != hash || !value.Equal(saved["schema"], 1) && !failed || len(saved) != 8 || !workflowID.MatchString(round) || rounds[round] || saved["primary"] != c["primary"] || saved["claim"] != c["claim"] || saved["original_sha256"] != value.Hash(original) {
			return nil, errors.New("unsupported or damaged original completion evidence")
		}
		rounds[round] = true
		parsed, err := completionObject(original)
		if !failed && (err != nil || !value.Equal(parsed, saved["report"])) {
			return nil, errors.New("completion normalized report differs from original")
		}
		native, err := s.validateCompletionTerminal(context.Background(), value.String(entry["key"]), round, value.Obj(saved["native_result"]), failed)
		if err != nil {
			return nil, err
		}
		if native["text"] != string(original) {
			return nil, errors.New("completion original differs from SDK receipt")
		}
		// A failed last check must replace any earlier successful report with nil.
		lastCheckReport = value.Obj(saved["report"])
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
		if err != nil || value.MustDigest(saved) != hash || !value.Equal(saved["schema"], 1) || len(saved) != 7 || !workflowID.MatchString(value.String(saved["round"])) || saved["primary"] != c["primary"] || saved["claim"] != c["claim"] || saved["round"] != c["round"] || saved["original_sha256"] != value.Hash(original) {
			return nil, errors.New("damaged interrupted completion original")
		}
	}
	switch c["outcome"] {
	case "complete":
		report := lastCheckReport
		if len(checks) == 0 {
			report = value.Obj(primary["normalized"])
			original, err := base64.StdEncoding.Strict().DecodeString(value.String(primary["original"]))
			if err != nil {
				return nil, err
			}
			parsed, err := completionObject(original)
			if err != nil || !value.Equal(parsed["checklist"], report["checklist"]) {
				return nil, errors.New("primary completion evidence differs from original")
			}
		}
		if err := ValidateChecklistReport(value.Obj(c["contract"]), report); err != nil {
			return nil, err
		}
	case "pending", "running", "failed", "interrupted", "uncertain":
		if c["outcome"] == "failed" && used != value.Int(value.Obj(c["contract"])["max_checks"]) {
			return nil, errors.New("damaged exhausted completion allowance")
		}
		if c["outcome"] != "failed" && (!workflowID.MatchString(value.String(c["round"])) || rounds[value.String(c["round"])] || used >= value.Int(value.Obj(c["contract"])["max_checks"])) {
			return nil, errors.New("damaged pending completion round")
		}
	default:
		return nil, errors.New("unsupported completion disposition")
	}
	return c, nil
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
		if entry["invalidated"] != nil || entry["checklist"] != nil {
			return errors.New("retained recovery obligations block completion")
		}
		if entry["claim"] != nil || saved["status"] != "complete" || saved["fingerprint"] != c.Fingerprint {
			return errors.New("completion requires unchanged terminal primary evidence")
		}
		if problem := s.savedNativeDiagnostic(c, saved); problem != nil {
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
	return s.finishCompletion(ctx, c, round, original, report, receipt, false)
}

// FailCompletion records a proven terminal native response without inventing a
// normalized semantic report. Its submission remains charged across sessions.
func (s *Store) FailCompletion(ctx context.Context, c Capture, round string, original []byte, receipt value.Map) error {
	_, err := s.finishCompletion(ctx, c, round, original, nil, receipt, true)
	return err
}
func (s *Store) finishCompletion(ctx context.Context, c Capture, round string, original []byte, report, receipt value.Map, failed bool) (bool, error) {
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
		artifact := value.Map{"schema": 1, "primary": state["primary"], "claim": state["claim"], "round": round, "original": base64.StdEncoding.EncodeToString(original), "original_sha256": value.Hash(original), "report": report}
		if failed {
			artifact["schema"], artifact["disposition"] = 2, "failed"
			delete(artifact, "report")
		}
		reference, err := s.completionTerminalReference(ctx, c.Key, round, original, receipt, failed)
		if err != nil {
			return err
		}
		artifact["native_result"] = reference
		// Normalized evidence must be the native output, never a caller's replacement.
		parsed, err := completionObject(original)
		if !failed && (err != nil || !value.Equal(parsed, report)) {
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
		accepted = !failed && ValidateChecklistReport(c.Checklist, report) == nil
		state["outcome"] = "complete"
		delete(state, "round")
		if !accepted {
			state["outcome"] = "failed"
			used, err := s.completionUsage(entry, checks)
			if err != nil {
				return err
			}
			if used < value.Int(c.Checklist["max_checks"]) {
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

// CapturedAssignment reads the existing content-addressed assignment, without
// duplicating a configuration snapshot in completion state. Historical checks
// use its original inputs, rather than replacing them with today's checkout.
func (s *Store) CapturedAssignment(c Capture) (value.Map, error) {
	resource := value.Obj(value.Obj(c.Components["inputs"])["assignment"])
	maintenance := false
	if resource == nil && value.Obj(c.Components["skill"])["identity"] == "dk-workflows:dk-repo-decisions" {
		resource = value.Obj(value.Obj(c.Components["inputs"])["investigation"])
		maintenance = resource != nil
	}
	hash := value.String(resource["sha256"])
	if resource["kind"] != "file" || !workflowHash.MatchString(hash) {
		return nil, errors.New("missing original captured assignment")
	}
	path := filepath.Join(s.Root, "inputs", hash+".json")
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if filepath.Dir(resolved) != filepath.Join(s.Root, "inputs") {
		return nil, errors.New("captured assignment escapes retained store")
	}
	original, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if value.Hash(original) != hash {
		return nil, errors.New("damaged original captured assignment")
	}
	snapshot, err := value.Object(original)
	if err != nil {
		return nil, err
	}
	if maintenance {
		// Read the original controller-owned format in place. This projection
		// adds no store or rewritten original; all non-input controls remain
		// governing during the ordinary refresh comparison.
		task := value.Obj(c.Components["task"])
		if snapshot["phase"] != "maintenance" || value.Obj(snapshot["input"]) == nil || value.Obj(snapshot["agent"]) == nil || snapshot["policy"] == nil || !strings.HasPrefix(value.String(task["id"]), "repo-decisions/maintenance/") {
			return nil, errors.New("unsupported original investigation assignment")
		}
		controls := value.Merge(snapshot, value.Map{})
		delete(controls, "input")
		return value.Map{"request": value.Map{"id": task["id"], "instructions": task["instructions"], "inputs": snapshot["input"]}, "source_files": value.Map{}, "investigation_controls": controls}, nil
	}
	if value.Obj(snapshot["request"]) == nil || value.Obj(snapshot["source_files"]) == nil {
		return nil, errors.New("damaged captured assignment fields")
	}
	return snapshot, nil
}

// HistoricalAssignment reads an exact completed native original from retained attempts.
// It is historical evidence only: it never establishes current completion or
// permits reuse of the old native result for a changed assignment.
func (s *Store) HistoricalAssignment(key, fingerprint string, native value.Map) (value.Map, value.Map, error) {
	manifest, err := s.Read()
	if err != nil {
		return nil, nil, err
	}
	entry := value.Obj(value.Obj(manifest["entries"])[key])
	for _, raw := range value.List(entry["attempts"]) {
		attempt := value.Obj(raw)
		if attempt["fingerprint"] != fingerprint || attempt["status"] != "complete" {
			continue
		}
		components, err := s.captureReference(value.Obj(attempt["capture"]), fingerprint)
		if err != nil {
			return nil, nil, err
		}
		if value.Obj(components["task"])["id"] != native["assignment"] {
			return nil, nil, errors.New("historical capture task differs from native assignment")
		}
		file := value.String(attempt["result"])
		saved, err := s.Saved(value.Map{"key": key, "result": value.Map{"file": file, "hash": strings.TrimSuffix(file, ".json"), "fingerprint": fingerprint}})
		if err != nil {
			return nil, nil, err
		}
		evidence, err := base64.StdEncoding.Strict().DecodeString(value.String(value.Obj(saved["native_execution"])["evidence"]))
		if err != nil {
			return nil, nil, err
		}
		provenance, err := value.Object(evidence)
		if err != nil {
			return nil, nil, err
		}
		if saved["original_sha256"] != native["original_sha256"] || !value.Equal(value.Obj(provenance["invocation"])["native_result"], native) {
			continue
		}
		assignment, err := s.CapturedAssignment(Capture{Key: key, Components: components})
		return assignment, value.Obj(saved["normalized"]), err
	}
	return nil, nil, errors.New("exact original accepted assignment unavailable")
}

// Report projects every immutable contributing check without changing the
// primary original. Failed earlier rounds can carry findings that remain relevant
// after later acceptance or a completion-contract refresh.
func (s *Store) Report(key string, reference value.Map) (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	entry := value.Obj(value.Obj(m["entries"])[key])
	if !value.Equal(entry["result"], reference) {
		return nil, errors.New("primary result changed during report projection")
	}
	saved, err := s.Saved(entry)
	if err != nil {
		return nil, err
	}
	report := value.Clone(value.Obj(saved["normalized"])).(value.Map)
	state, err := s.completion(entry)
	if err != nil {
		return nil, err
	}
	if state == nil || len(value.List(state["checks"])) == 0 {
		return report, nil
	}
	findings := []any{}
	seen := map[string]bool{}
	appendFindings := func(raw any) {
		for _, finding := range value.List(raw) {
			hash := value.MustDigest(finding)
			if !seen[hash] {
				findings = append(findings, finding)
				seen[hash] = true
			}
		}
	}
	appendFindings(report["findings"])
	for _, raw := range value.List(state["checks"]) {
		ref := value.Obj(raw)
		check, err := storage.Read(filepath.Join(s.Root, "results", value.String(ref["file"])))
		if err != nil {
			return nil, err
		}
		report := value.Obj(check["report"])
		if value.Equal(check["schema"], 2) {
			original, err := base64.StdEncoding.Strict().DecodeString(value.String(check["original"]))
			if err != nil {
				return nil, err
			}
			report, _ = completionObject(original)
		}
		appendFindings(report["findings"])
	}
	report["findings"], report["completion_evidence"] = findings, value.Clone(state["checks"])
	return report, nil
}
