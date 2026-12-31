package tasks

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"path/filepath"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type costs struct {
	providers value.Map
	findings  int
	seen      map[string]bool
	missing   int
	sums      map[string]*big.Rat
	counts    map[string]int
}

// Sum the receipt decimals before rounding. No price table, report field
// or subscription estimate can establish the amount actually charged.
func (c *costs) add(native value.Map) error {
	cost := value.Obj(native["cost"])
	id := value.String(native["taskId"])
	if id == "" || cost["taskId"] != id || cost["provider"] != native["provider"] || cost["agent"] != native["agent"] {
		return errors.New("invalid SDK cost identity")
	}
	if c.seen[id] {
		return nil
	}
	c.seen[id] = true
	provider := value.String(native["provider"])
	if provider != "codex" && provider != "claude" {
		provider = "other"
	}
	if c.providers == nil {
		c.providers = value.Map{}
	}
	usage := value.Obj(c.providers[provider])
	if usage == nil {
		usage = value.Map{}
		c.providers[provider] = usage
	}
	usage["receipts"] = value.Int(usage["receipts"]) + 1
	for _, row := range value.List(cost["models"]) {
		for key, label := range map[string]string{"input": "input_tokens", "output": "output_tokens", "cacheRead": "cache_read_tokens", "cacheWrite": "cache_write_tokens"} {
			raw := value.Obj(row)[key]
			if raw == nil {
				continue
			}
			count := value.Int(raw)
			total := value.Int(usage[label])
			if count < 0 || !value.Equal(count, raw) || count+total < total {
				return errors.New("invalid provider usage")
			}
			usage[label] = total + count
		}
	}
	for field, total := range c.sums {
		raw := cost[field]
		if raw == nil {
			continue
		}
		n, ok := raw.(json.Number)
		if !ok || len(n) > 64 {
			return errors.New("invalid SDK cost")
		}
		amount, ok := new(big.Rat).SetString(n.String())
		if !ok || amount.Sign() < 0 || amount.Num().BitLen() > 2048 || amount.Denom().BitLen() > 2048 {
			return errors.New("invalid SDK amount")
		}
		total.Add(total, amount)
		c.counts[field]++
	}
	return nil
}

func (s *Store) attemptCosts(ctx context.Context, entry, attempt value.Map, c *costs) error {
	name := value.String(attempt["result"])
	if name == "" {
		c.missing++
		return nil
	}
	hash := strings.TrimSuffix(name, ".json")
	if !workflowHash.MatchString(hash) || name != hash+".json" {
		return errors.New("damaged attempt result reference")
	}
	ref := value.Map{"file": name, "hash": hash, "fingerprint": attempt["fingerprint"]}
	saved, err := s.Saved(value.Map{"key": entry["key"], "result": ref})
	if err != nil || saved["claim"] != attempt["id"] {
		return errors.Join(err, errors.New("attempt result unavailable"))
	}
	c.findings += len(value.List(value.Obj(saved["normalized"])["findings"]))
	encoded := value.String(value.Obj(saved["native_execution"])["evidence"])
	if encoded == "" || attempt["capture"] == nil {
		c.missing++
	} else {
		components, err := s.captureReference(value.Obj(attempt["capture"]), value.String(attempt["fingerprint"]))
		if err != nil {
			return err
		}
		data, err := base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil {
			return err
		}
		observed, err := value.Object(data)
		if err != nil {
			return err
		}
		required, err := NativeRequired(components)
		if err != nil {
			return err
		}
		if required && components["go_external_review"] == nil && sdkInvocation(components, observed) && s.savedNativeDiagnostic(Capture{Components: components}, saved) == nil {
			if err := c.add(value.Obj(value.Obj(observed["invocation"])["receipt"])); err != nil {
				return err
			}
		} else {
			c.missing++
		}
	}
	var gate value.Map
	if history := value.Obj(attempt["acceptance"]); history != nil {
		artifact, err := storage.Read(filepath.Join(s.Root, "results", value.String(history["file"])))
		if err != nil || value.MustDigest(artifact) != history["hash"] {
			return errors.Join(err, errors.New("changed completion history"))
		}
		gate = value.Obj(artifact["go_completion"])
	} else if value.Obj(entry["go_completion"])["claim"] == attempt["id"] {
		if _, err := s.completion(entry); err != nil {
			return err
		}
		gate = value.Obj(entry["go_completion"])
	}
	if gate == nil {
		return nil
	}
	if gate["primary"] != hash || gate["claim"] != attempt["id"] {
		return errors.New("different completion assignment")
	}
	if gate["stopped_result"] != nil {
		c.missing++
	}
	for _, raw := range value.List(gate["checks"]) {
		ref := value.Obj(raw)
		response, err := storage.Read(filepath.Join(s.Root, "results", value.String(ref["file"])))
		if err != nil || value.MustDigest(response) != ref["hash"] {
			return errors.Join(err, errors.New("changed completion receipt"))
		}
		native, err := s.validateCompletionTerminal(ctx, value.String(entry["key"]), value.String(response["round"]), value.Obj(response["native_result"]), response["disposition"] == "failed")
		if err != nil {
			return err
		}
		if err := c.add(native); err != nil {
			return err
		}
	}
	return nil
}

// Spending projects one subject's retained attempts. A linked development
// run shares allowance counters but never imports the owner's task results.
func (s *Store) Spending(ctx context.Context, run string) (value.Map, error) {
	m, err := s.Read()
	if err != nil {
		return nil, err
	}
	progress, err := s.progressState(m, run)
	if err != nil {
		return nil, err
	}
	runs, err := s.budgetRuns(m)
	if err != nil {
		return nil, err
	}
	state := value.Obj(runs[run])
	review, err := ReviewBudget(state)
	if err != nil {
		return nil, err
	}
	consumed := value.Map{}
	for _, field := range []string{"retries", "ci_repairs", "ci_reruns"} {
		total := 0
		for _, count := range value.Obj(state[field]) {
			total += value.Int(count)
		}
		consumed[field] = total
	}
	c := costs{seen: map[string]bool{}, counts: map[string]int{}, sums: map[string]*big.Rat{"estimatedUsd": {}, "knownEstimatedUsd": {}, "reportedUsd": {}, "chargedUsd": {}}}
	attempts := 0
	for _, raw := range value.Obj(m["entries"]) {
		entry := value.Obj(raw)
		for _, a := range value.List(entry["attempts"]) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			attempt := value.Obj(a)
			if attempt["run"] != run {
				continue
			}
			attempts++
			if err := s.attemptCosts(ctx, entry, attempt, &c); err != nil {
				return nil, err
			}
		}
	}
	totals := value.Map{}
	for field, total := range c.sums {
		var amount any
		count := c.counts[field]
		if count > 0 {
			amount = total.FloatString(12)
		}
		totals[field] = value.Map{"observed_usd": amount, "receipts": count, "complete": field != "knownEstimatedUsd" && count > 0 && count == len(c.seen) && c.missing == 0}
	}
	return value.Map{"providers": c.providers, "findings": c.findings, "run": run, "attempts": attempts, "progress_count": len(value.List(progress["progress"])), "review_budget": review, "consumed": consumed, "sdk_receipts": len(c.seen), "unverified": c.missing, "cost": totals}, nil
}
