package config

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

var partitionFile = regexp.MustCompile(`^pr-[1-9][0-9]*\.json$`)
var partitionURL = regexp.MustCompile("^https://([a-z0-9.-]+)/([a-z0-9_.-]+)/([a-z0-9_.-]+)/pull/([1-9][0-9]*)$")

func partitionIdentity(pr string) (string, string, error) {
	parts := partitionURL.FindStringSubmatch(pr)
	if parts == nil {
		return "", "", errors.New("PR partition policy requires canonical HTTPS PR URL")
	}
	for _, part := range parts[1:4] {
		if part == "." || part == ".." {
			return "", "", errors.New("invalid PR partition identity")
		}
	}
	return strings.Join(parts[1:4], "/"), filepath.Join(parts[1], parts[2], parts[3], "pr-"+parts[4]+".json"), nil
}

func partitionPolicy(saved value.Map) value.Map {
	history := value.List(saved["history"])
	if len(history) == 0 {
		return value.Map{"enabled": true, "instructions": nil}
	}
	return value.Obj(value.Obj(history[len(history)-1])["policy"])
}

func partitionDecision(history []any, action, reason, source, instructions any) (value.Map, error) {
	if !value.Text(reason) || !value.Text(source) {
		return nil, errors.New("partition decision needs reason and source")
	}
	policy := value.Merge(partitionPolicy(value.Map{"history": history}), value.Map{})
	var previous any
	if len(history) > 0 {
		previous = value.Obj(history[len(history)-1])["id"]
	}
	switch action {
	case "enable", "disable":
		policy["enabled"] = action == "enable"
	case "instructions":
		if !value.Text(instructions) {
			return nil, errors.New("expected partition instructions")
		}
		policy["enabled"], policy["instructions"] = true, instructions
	case "clear-instructions":
		policy["instructions"] = nil
	case "reset":
		policy = partitionPolicy(nil)
	default:
		return nil, errors.New("invalid partition action")
	}
	entry := value.Map{"revision": len(history) + 1, "action": action, "policy": policy, "reason": reason, "source": source, "previous": previous}
	entry["id"] = value.MustDigest(entry)
	return entry, nil
}

func validatePartition(saved value.Map, pr string) error {
	history, declines := value.List(saved["history"]), value.List(saved["declines"])
	if len(saved) != 4 || !value.Equal(saved["schema_version"], 1) || saved["pr_url"] != pr || history == nil || declines == nil {
		return errors.New("invalid PR partition policy")
	}
	for i, raw := range history {
		row := value.Obj(raw)
		want, err := partitionDecision(history[:i], row["action"], row["reason"], row["source"], value.Obj(row["policy"])["instructions"])
		if err != nil || !value.Equal(row, want) {
			return errors.New("changed PR partition decision")
		}
	}
	seen := map[string]bool{}
	for _, raw := range declines {
		row := value.Merge(value.Obj(raw), value.Map{})
		id := value.String(row["id"])
		delete(row, "id")
		if seen[id] || id != value.MustDigest(row) || (row["behavior"] != "evacuate_unrelated" && row["behavior"] != "split_related") || !value.Text(row["action_id"]) || !value.Text(row["reason"]) || !value.Text(row["source"]) {
			return errors.New("invalid partition decline")
		}
		seen[id] = true
		if ref, ok := row["proposal"]; ok {
			proposal := value.Obj(ref)
			if len(proposal) != 4 || !filepath.IsAbs(value.String(proposal["state"])) {
				return errors.New("invalid partition proposal")
			}
			for _, key := range []string{"state", "snapshot_key", "head", "tree"} {
				if !value.Text(proposal[key]) {
					return errors.New("invalid partition proposal field")
				}
			}
			delete(row, "proposal")
		}
		if len(row) != 4 {
			return errors.New("unexpected partition decline field")
		}
	}
	return nil
}

func projectPartition(op value.Map, pr string, raw []byte) ([]byte, error) {
	for k := range op {
		if op["action"] == "decline" && (k == "behavior" || k == "action_id" || k == "proposal") {
			continue
		}
		if k != "action" && k != "domain" && k != "scope" && k != "reason" && k != "source" && !(k == "instructions" && op["action"] == "instructions") {
			return nil, errors.New("unexpected partition operation field")
		}
	}
	saved := value.Map{"schema_version": 1, "pr_url": pr, "history": []any{}, "declines": []any{}}
	if raw != nil {
		prior, err := domainValue("pr-partition", pr, raw)
		if err != nil {
			return nil, err
		}
		saved = value.Obj(prior)
	}
	if op["action"] == "decline" {
		entry := value.Map{"behavior": op["behavior"], "action_id": op["action_id"], "reason": op["reason"], "source": op["source"]}
		if ref, ok := op["proposal"]; ok {
			entry["proposal"] = ref
		}
		entry["id"] = value.MustDigest(entry)
		declines := value.List(saved["declines"])
		for _, prior := range declines {
			if value.Equal(prior, entry) {
				return raw, nil
			}
		}
		saved["declines"] = append(declines, entry)
		if err := validatePartition(saved, pr); err != nil {
			return nil, err
		}
		data, err := value.Canonical(saved)
		return append(data, '\n'), err
	}
	history := value.List(saved["history"])
	reason, supplied := op["reason"]
	source := op["source"]
	if op["action"] == "instructions" {
		if !supplied {
			reason = "Use the recorded conditions to decide whether to partition."
		}
		if source == nil {
			source = op["instructions"]
		}
	}
	if source == nil {
		source = reason
	}
	entry, err := partitionDecision(history, op["action"], reason, source, op["instructions"])
	if err != nil {
		return nil, err
	}
	if len(history) > 0 {
		previous := value.Obj(history[len(history)-1])
		if previous["action"] == entry["action"] && previous["reason"] == entry["reason"] && previous["source"] == entry["source"] && value.Equal(previous["policy"], entry["policy"]) {
			return raw, nil
		}
	}
	saved["history"] = append(history, entry)
	data, err := value.Canonical(saved)
	return append(data, '\n'), err
}

// Partition returns the validated policy, source history and declines for this
// PR only. Omitted settings use the shipped opt-in default.
func (l Loader) Partition(repository, upstream, pr string) (value.Map, error) {
	pr = strings.TrimSuffix(strings.ToLower(pr), "/")
	snapshot, err := l.DomainSnapshotForPR([]string{"pr-partition"}, repository, upstream, pr)
	if err != nil {
		return nil, err
	}
	layer := value.Obj(value.Obj(snapshot["pr-partition"])["pr"])
	saved := value.Obj(layer["value"])
	declines := value.List(saved["declines"])
	if declines == nil {
		declines = []any{}
	}
	path, err := l.domainPath("pr-partition", pr)
	if err != nil {
		return nil, err
	}
	policy := partitionPolicy(saved)
	history := value.List(saved["history"])
	var decision, origin value.Map
	source := "default"
	if len(history) > 0 {
		decision = value.Obj(history[len(history)-1])
		source = "pr"
	} else {
		history = []any{}
	}
	if policy["instructions"] != nil {
		for i := len(history) - 1; i >= 0; i-- {
			row := value.Obj(history[i])
			if row["action"] == "instructions" && value.Obj(row["policy"])["instructions"] == policy["instructions"] {
				origin = value.Map{"revision": row["revision"], "id": row["id"], "reason": row["reason"], "source": row["source"]}
				break
			}
		}
	}
	// Declines are scoped to an individual candidate, independently of policy.
	fingerprint := value.MustDigest(value.Map{"pr_url": pr, "policy": policy, "decision": decision["id"]})
	return value.Map{"pr_url": pr, "policy": policy, "enabled": policy["enabled"], "instructions": policy["instructions"], "instructions_source": origin, "configured": decision != nil, "source": source, "file": path, "decision": decision, "declines": declines, "revision": layer["revision"], "history": history, "fingerprint": fingerprint}, nil
}
