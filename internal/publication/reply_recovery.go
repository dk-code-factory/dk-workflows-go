package publication

import (
	"context"
	"errors"

	"github.com/dk-code-factory/dk-workflows-go/internal/storage"
	"github.com/dk-code-factory/dk-workflows-go/internal/tasks"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func lastReplyDecision(op value.Map) value.Map {
	rows := value.List(op["reply_dispositions"])
	if len(rows) == 0 {
		return nil
	}
	return value.Obj(rows[len(rows)-1])
}

func observedReply(op value.Map, fingerprint string) bool {
	for _, raw := range value.List(op["reply_observations"]) {
		row := value.Obj(raw)
		if row["fingerprint"] == fingerprint && value.MustDigest(row["snapshot"]) == fingerprint {
			return true
		}
	}
	return false
}

func (j Journal) currentReplyDecision(ctx context.Context, op value.Map) (value.Map, error) {
	d := lastReplyDecision(op)
	if d["decision"] != "no_replacement" && d["decision"] != "replacement_required" || !value.Text(d["reason"]) || !value.Text(d["disposition_id"]) {
		return nil, errors.New("explicit reply disposition required")
	}
	snap, err := j.replySnapshot(ctx, op)
	if err != nil {
		return nil, err
	}
	fingerprint := value.MustDigest(snap)
	if d["observation"] != fingerprint || !observedReply(op, fingerprint) || !value.Equal(d["snapshot"], snap) || d["decision"] == "replacement_required" && snap["reply_state"] == "present" {
		return nil, errors.New("reply evidence changed, inspect and reassess")
	}
	return d, nil
}

func (j Journal) recoverReply(ctx context.Context, path string, op value.Map, action string, d value.Map) (value.Map, error) {
	if _, err := replyRequest(op); err != nil {
		return nil, err
	}
	if action == "reconcile-reply" {
		record, err := j.currentReplyDecision(ctx, op)
		if err != nil {
			return nil, err
		}
		if record["decision"] == "replacement_required" {
			linked := value.String(record["replacement_operation"])
			replacement, err := j.Load(linked)
			if err != nil {
				return nil, errors.Join(err, errors.New("verified linked replacement required"))
			}
			a, err := replyRequest(replacement)
			if err != nil || !replacementMatches(path, op, record, a) {
				return nil, errors.New("linked replacement is not verified for this decision")
			}
			snap, err := j.replySnapshot(ctx, replacement)
			if err != nil || snap["reply_state"] != "present" {
				return nil, errors.Join(err, errors.New("replacement is no longer present"))
			}
		}
		return value.Map{"operation": path, "historical_receipt": op["receipt"], "disposition": record}, nil
	}
	snap, err := j.replySnapshot(ctx, op)
	if action == "inspect-reply" {
		observation := value.Map{"state": "evidence_unavailable", "reason": "could not verify current reply evidence"}
		if err == nil {
			observation = value.Map{"snapshot": snap, "fingerprint": value.MustDigest(snap)}
		}
		op["reply_observations"] = append(value.List(op["reply_observations"]), observation)
		if save := storage.Write(path, op); save != nil || err != nil {
			return nil, errors.Join(err, save)
		}
		return value.Merge(observation, value.Map{"operation": path, "historical_receipt": op["receipt"]}), nil
	}
	if err != nil {
		return nil, err
	}
	fingerprint := value.MustDigest(snap)
	if action != "dispose-reply" || len(d) != 3 || !value.Text(d["reason"]) || d["decision"] != "no_replacement" && d["decision"] != "replacement_required" || d["decision"] == "replacement_required" && snap["reply_state"] == "present" || d["observation"] != fingerprint || !observedReply(op, fingerprint) {
		return nil, errors.New("current inspected reply and applicable decision with reason required")
	}
	prior := lastReplyDecision(op)
	if value.Equal(projection(prior, "decision", "reason", "observation"), d) && value.Equal(prior["snapshot"], snap) {
		return value.Map{"operation": path, "disposition": prior, "reused": true}, nil
	}
	if linked := value.String(prior["replacement_operation"]); linked != "" {
		replacement, err := j.Load(linked)
		if err != nil || replacement["status"] == "pending" {
			return nil, errors.Join(err, errors.New("reconcile uncertain replacement first"))
		}
	}
	record := value.Merge(d, value.Map{"snapshot": snap, "disposition_id": tasks.ID()})
	op["reply_dispositions"] = append(value.List(op["reply_dispositions"]), record)
	if err := storage.Write(path, op); err != nil {
		return nil, err
	}
	return value.Map{"operation": path, "disposition": record, "reused": false}, nil
}

func replacementMatches(path string, original, d, a value.Map) bool {
	prior := value.Obj(value.Obj(original["request"])["approved"])
	if value.Equal(a["existing_reply"], value.Obj(original["receipt"])["id"]) || a["replaces"] != path || a["reply_disposition"] != d["disposition_id"] || d["decision"] != "replacement_required" || !value.Text(a["authorization"]) || value.Obj(a["publication_authority"]) == nil || a["head"] != value.Obj(value.Obj(d["snapshot"])["pr"])["headRefOid"] {
		return false
	}
	for _, k := range []string{"kind", "pr", "source", "parent", "actor"} {
		if !value.Equal(a[k], prior[k]) {
			return false
		}
	}
	return true
}

// Under the target dispatch lock, reserve exactly one operation per decision.
// Retrying the same path repairs a crash after preparation but before linking.
func (j Journal) linkReplacement(ctx context.Context, a value.Map, path string) error {
	if a["replaces"] == nil && a["reply_disposition"] == nil {
		return nil
	}
	originalPath, err := j.owned(value.String(a["replaces"]))
	if err != nil {
		return err
	}
	original, err := j.Load(originalPath)
	if err != nil {
		return err
	}
	if value.Obj(original["request"])["target"] != normalizedTarget(value.String(a["pr"])) {
		return errors.New("replacement belongs to another PR")
	}
	d, err := j.currentReplyDecision(ctx, original)
	if err != nil {
		return err
	}
	if !replacementMatches(originalPath, original, d, a) || d["replacement_operation"] != nil && d["replacement_operation"] != path {
		return errors.New("replacement requires separate authorization for the exact current obligation")
	}
	if path == "" || d["replacement_operation"] == path {
		return nil
	}
	d["replacement_operation"] = path
	return storage.Write(originalPath, original)
}
