package tasks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// Raw argv is capped at 64 KiB and each output stream at 64 KiB. JSON can
// expand each byte sixfold. These encoded bounds retain both argv copies,
// both streams, their base64 byte prefixes (at most 88 KiB each), and bounded
// display/identity/error fields without truncating the authoritative evidence.
const projectIntentBytes = 1 << 20
const projectReceiptBytes = 3 << 20
const projectExecutionBytes = 5 << 20

func projectExecutionJSON(v any, limit int) ([]byte, error) {
	data, err := value.Canonical(v)
	if err != nil {
		return nil, err
	}
	if len(data)+1 > limit {
		return nil, errors.New("encoded project execution evidence exceeds bound")
	}
	return append(data, '\n'), nil
}

var projectExecutionID = regexp.MustCompile(`^[a-f0-9]{32}$`)

// Project executions share the task manifest, lock and immutable result directory.
// A pending intent is possible execution, including after its owner disappears;
// neither a changed tree nor native recovery authorizes replay of that effect.
func (s *Store) BeginProjectExecution(ctx context.Context, assignment, operation string, intent value.Map) (string, error) {
	if assignment == "" || operation == "" || intent == nil {
		return "", errors.New("project execution needs an assignment, operation and input evidence")
	}
	// Admission includes the outer identities, so every admitted intent plus a
	// bounded receipt fits the same recoverable immutable envelope.
	if _, err := projectExecutionJSON(value.Map{"assignment": assignment, "operation": operation, "intent": intent}, projectIntentBytes); err != nil {
		return "", err
	}
	id := ID()
	err := s.transaction(ctx, func(m value.Map) error {
		catalog := value.Obj(m["go_project_executions"])
		if catalog == nil {
			catalog = value.Map{}
			m["go_project_executions"] = catalog
		}
		key := value.MustDigest([]string{assignment, operation})
		row := value.Obj(catalog[key])
		if row == nil {
			row = value.Map{"version": 1, "assignment": assignment, "operation": operation, "attempts": []any{}}
			catalog[key] = row
		}
		attempts := value.List(row["attempts"])
		for _, raw := range attempts {
			prior := value.Obj(raw)
			if prior["state"] == "terminal" {
				ref := value.Obj(prior["result"])
				data, _, err := storage.ReadRegular(filepath.Join(s.Root, "results", value.String(ref["file"])), projectExecutionBytes)
				if err != nil {
					return err
				}
				envelope, err := value.Object(data)
				if err != nil {
					return err
				}
				if value.Obj(envelope["receipt"])["effect_uncertain"] == true {
					return errors.New("source effect needs reconciliation; retained receipt prohibits replay")
				}
			}
			if prior["state"] == "pending" {
				return errors.New("project execution is uncertain or still running; inspect retained intent, never replay automatically")
			}
		}
		if len(attempts) >= 64 {
			return errors.New("project execution allowance exhausted for this assignment and operation")
		}
		row["attempts"] = append(attempts, value.Map{"id": id, "state": "pending", "started_at": time.Now().UTC().Format(time.RFC3339Nano), "intent": value.Clone(intent)})
		return nil
	})
	return id, err
}

// FinishProjectExecution never discards a launch on cancellation or failed
// acceptance. The caller supplies observed process facts, not semantic success.
func (s *Store) FinishProjectExecution(ctx context.Context, assignment, operation, id string, receipt value.Map) (value.Map, error) {
	var err error
	receipt, err = projectReceipt(receipt)
	if err != nil {
		return nil, err
	}
	if _, err := projectExecutionJSON(receipt, projectReceiptBytes); err != nil {
		return nil, err
	}
	var reference value.Map
	err = s.transaction(ctx, func(m value.Map) error {
		key := value.MustDigest([]string{assignment, operation})
		row := value.Obj(value.Obj(m["go_project_executions"])[key])
		for _, raw := range value.List(row["attempts"]) {
			attempt := value.Obj(raw)
			if attempt["id"] != id {
				continue
			}
			if err := validateSourceEffectReceipt(value.Obj(attempt["intent"]), receipt); err != nil {
				return err
			}
			envelope := value.Map{"version": 1, "assignment": assignment, "operation": operation, "id": id, "intent": attempt["intent"], "receipt": value.Clone(receipt)}
			encoded, err := projectExecutionJSON(envelope, projectExecutionBytes)
			if err != nil {
				return err
			}
			name := "project-" + id + ".json"
			path := filepath.Join(s.Root, "results", name)
			if previousBytes, _, err := storage.ReadRegular(path, projectExecutionBytes); err == nil {
				previous, err := value.Object(previousBytes)
				if err != nil {
					return err
				}
				if !value.Equal(previous, envelope) {
					return errors.New("immutable project execution receipt collision")
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			} else if err = storage.Atomic(path, encoded); err != nil {
				return err
			}
			bytes, _, err := storage.ReadRegular(path, projectExecutionBytes)
			if err != nil {
				return err
			}
			reference = value.Map{"file": name, "hash": value.Hash(bytes), "execution_id": id}
			if attempt["state"] == "terminal" && !value.Equal(attempt["result"], reference) {
				return errors.New("immutable project execution result changed")
			}
			attempt["state"], attempt["result"] = "terminal", reference
			return nil
		}
		return errors.New("unknown project execution; cannot manufacture an admission")
	})
	return reference, err
}

func (s *Store) validateProjectExecutions(m value.Map) error {
	raw, exists := m["go_project_executions"]
	if !exists {
		return nil
	}
	catalog := value.Obj(raw)
	if catalog == nil {
		return errors.New("damaged project execution history")
	}
	for key, raw := range catalog {
		row := value.Obj(raw)
		assignment, operation := value.String(row["assignment"]), value.String(row["operation"])
		attempts := value.List(row["attempts"])
		if !value.Equal(row["version"], 1) || len(row) != 4 || assignment == "" || operation == "" || key != value.MustDigest([]string{assignment, operation}) || attempts == nil || len(attempts) == 0 || len(attempts) > 64 {
			return errors.New("damaged project execution identity or allowance")
		}
		seen := map[string]bool{}
		for _, raw := range attempts {
			a := value.Obj(raw)
			id := value.String(a["id"])
			if !projectExecutionID.MatchString(id) || seen[id] || value.Obj(a["intent"]) == nil || !value.Text(a["started_at"]) {
				return errors.New("damaged project execution admission")
			}
			if _, err := projectExecutionJSON(value.Map{"assignment": assignment, "operation": operation, "intent": a["intent"]}, projectIntentBytes); err != nil {
				return err
			}
			seen[id] = true
			switch a["state"] {
			case "pending":
				if len(a) != 4 {
					return errors.New("damaged pending project admission")
				}
				if _, exists := a["result"]; exists {
					return errors.New("unfinished project execution claims a result")
				}
			case "terminal":
				if len(a) != 5 {
					return errors.New("damaged terminal project admission")
				}
				ref := value.Obj(a["result"])
				name := "project-" + id + ".json"
				if ref["file"] != name || ref["execution_id"] != id {
					return errors.New("damaged project execution reference")
				}
				data, _, err := storage.ReadRegular(filepath.Join(s.Root, "results", name), projectExecutionBytes)
				if err != nil || value.Hash(data) != ref["hash"] {
					return errors.New("missing or changed immutable project receipt")
				}
				envelope, err := value.Object(data)
				if err != nil {
					return fmt.Errorf("damaged project receipt identity: %w", err)
				}
				if effectErr := validateSourceEffectReceipt(value.Obj(envelope["intent"]), value.Obj(envelope["receipt"])); effectErr != nil {
					return effectErr
				}
				if _, byteErr := projectReceipt(value.Obj(envelope["receipt"])); byteErr != nil {
					return byteErr
				}
				if _, boundErr := projectExecutionJSON(envelope["receipt"], projectReceiptBytes); boundErr != nil {
					return boundErr
				}
				if !value.Equal(envelope["version"], 1) || len(envelope) != 6 || envelope["assignment"] != assignment || envelope["operation"] != operation || envelope["id"] != id || !value.Equal(envelope["intent"], a["intent"]) || value.Obj(envelope["receipt"]) == nil {
					return errors.New("damaged project receipt identity")
				}
			default:
				return errors.New("unsupported project execution state")
			}
		}
	}
	return nil
}

// ProjectExecutionStatus reconciles only an already written immutable terminal
// artifact. A missing terminal artifact remains uncertain; it never launches,
// infers success from an absent process, or spends another task allowance.
func (s *Store) ProjectExecutionStatus(ctx context.Context, assignment, operation string) (value.Map, error) {
	manifest, err := s.Read()
	if err != nil {
		return nil, err
	}
	if value.Obj(value.Obj(manifest["go_project_executions"])[value.MustDigest([]string{assignment, operation})]) == nil {
		return value.Map{"assignment": assignment, "operation": operation, "attempts": 0, "scope": "historical-execution-only", "state": "not-started"}, nil
	}
	var result value.Map
	err = s.transaction(ctx, func(m value.Map) error {
		row := value.Obj(value.Obj(m["go_project_executions"])[value.MustDigest([]string{assignment, operation})])
		attempts := value.List(row["attempts"])
		result = value.Map{"assignment": assignment, "operation": operation, "attempts": len(attempts), "scope": "historical-execution-only"}
		if len(attempts) == 0 {
			result["state"] = "not-started"
			return nil
		}
		last := value.Obj(attempts[len(attempts)-1])
		id := value.String(last["id"])
		name := "project-" + id + ".json"
		data, _, err := storage.ReadRegular(filepath.Join(s.Root, "results", name), projectExecutionBytes)
		if errors.Is(err, os.ErrNotExist) && last["state"] == "pending" {
			result["state"], result["execution_id"], result["intent"] = "uncertain", id, last["intent"]
			return nil
		}
		if err != nil {
			return err
		}
		envelope, err := value.Object(data)
		if err != nil {
			return fmt.Errorf("damaged interrupted project receipt; retain original intent: %w", err)
		}
		if effectErr := validateSourceEffectReceipt(value.Obj(envelope["intent"]), value.Obj(envelope["receipt"])); effectErr != nil {
			return effectErr
		}
		if _, byteErr := projectReceipt(value.Obj(envelope["receipt"])); byteErr != nil {
			return byteErr
		}
		if _, boundErr := projectExecutionJSON(envelope["receipt"], projectReceiptBytes); boundErr != nil {
			return boundErr
		}
		if !value.Equal(envelope["version"], 1) || len(envelope) != 6 || envelope["id"] != id || envelope["assignment"] != assignment || envelope["operation"] != operation || !value.Equal(envelope["intent"], last["intent"]) || value.Obj(envelope["receipt"]) == nil {
			return errors.New("damaged interrupted project receipt; retain original intent")
		}
		ref := value.Map{"file": name, "hash": value.Hash(data), "execution_id": id}
		last["state"], last["result"] = "terminal", ref
		result["state"], result["receipt"], result["execution_receipt"] = "terminal", envelope["receipt"], ref
		return nil
	})
	return result, err
}

// Source callback receipts add one typed observer disposition to the existing
// execution journal. Null/missing dispositions cannot become replay permission.
func validateSourceEffectReceipt(intent, receipt value.Map) error {
	if intent["kind"] != "source-effect" {
		return nil
	}
	if !value.Equal(intent["version"], 1) || value.Obj(intent["action"]) == nil || !workflowHash.MatchString(value.String(intent["recipe"])) || !workflowHash.MatchString(value.String(intent["before"])) || !workflowHash.MatchString(value.String(intent["profile"])) || !workflowHash.MatchString(value.String(intent["index_before"])) {
		return errors.New("unsupported or damaged source-effect intent")
	}
	uncertain, ok := receipt["effect_uncertain"].(bool)
	if !ok {
		return errors.New("missing explicit source-effect disposition")
	}
	authority, ok := receipt["authority_current"].(bool)
	if !ok {
		return errors.New("missing source-effect authority observation")
	}
	if !uncertain && !authority {
		return errors.New("source effect with unresolved authority requires reconciliation")
	}
	if !workflowHash.MatchString(value.String(receipt["before"])) || !workflowHash.MatchString(value.String(receipt["after"])) || receipt["before"] != intent["before"] {
		return errors.New("damaged source-effect tree evidence")
	}
	if receipt["index_before"] != intent["index_before"] || !workflowHash.MatchString(value.String(receipt["index_after"])) {
		return errors.New("damaged source-effect index evidence")
	}
	if _, ok := receipt["callback_receipt"]; !ok {
		return errors.New("missing callback observation")
	}
	if uncertain && !value.Text(receipt["error"]) {
		return errors.New("uncertain source effect lost its observed failure")
	}
	return nil
}

func (s *Store) ValidateProjectExecutionReference(ctx context.Context, assignment string, ref value.Map) error {
	_, err := s.ReadProjectExecutionReceipt(ctx, assignment, ref)
	return err
}

// ReadProjectExecutionReceipt reads an exact, immutable terminal execution
// without selecting the latest attempt or changing execution accounting.
func (s *Store) ReadProjectExecutionReceipt(ctx context.Context, assignment string, ref value.Map) (value.Map, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	execution := value.String(ref["execution_id"])
	name := value.String(ref["file"])
	if execution == "" || name != "project-"+execution+".json" || filepath.Base(name) != name || !value.Text(ref["hash"]) {
		return nil, errors.New("invalid project execution receipt reference")
	}
	raw, _, err := storage.ReadRegular(filepath.Join(s.Root, "results", name), projectExecutionBytes)
	if err != nil {
		return nil, err
	}
	envelope, err := value.Object(raw)
	if err != nil || value.Hash(raw) != ref["hash"] || envelope["id"] != execution || envelope["assignment"] != assignment ||
		!value.Equal(envelope["version"], 1) || len(envelope) != 6 || !value.Text(envelope["operation"]) {
		return nil, errors.Join(err, errors.New("project execution receipt changed"))
	}
	manifest, err := s.Read()
	if err != nil {
		return nil, err
	}
	row := value.Obj(value.Obj(manifest["go_project_executions"])[value.MustDigest([]string{assignment, value.String(envelope["operation"])})])
	for _, raw := range value.List(row["attempts"]) {
		attempt := value.Obj(raw)
		if attempt["id"] == execution && attempt["state"] == "terminal" && value.Equal(attempt["result"], ref) && value.Equal(attempt["intent"], envelope["intent"]) {
			receipt := value.Obj(envelope["receipt"])
			return receipt, validateSourceEffectReceipt(value.Obj(envelope["intent"]), receipt)
		}
	}
	return nil, errors.New("original project execution terminal record is unavailable")
}
