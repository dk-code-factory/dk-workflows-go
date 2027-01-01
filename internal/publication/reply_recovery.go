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
	if !value.Equal(a["parent"], prior["parent"]) && !(prior["kind"] == "reply-comment" && a["parent"] == nil && value.Equal(prior["parent"], value.Obj(prior["source"])["id"])) {
		return false
	}
	for _, k := range []string{"kind", "pr", "source", "actor"} {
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

// ManagedReplyRecovery checks historical effects for the same structured
// source before a fresh proof could create another send allowance. Only a
// disposition for this answer settles it. No replacement is sent here.
func (j Journal) ManagedReplyRecovery(ctx context.Context, approved value.Map) (value.Map, error) {
	if j.ReviewAPI == nil || value.Obj(approved["feedback_proof"]) == nil || value.Obj(approved["source"]) == nil || !value.Text(approved["pr"]) || approved["kind"] != "reply-inline" && approved["kind"] != "reply-comment" {
		return nil, errors.New("managed reply and live evidence required")
	}
	ops, err := j.Operations(value.String(approved["pr"]))
	if err != nil {
		return nil, err
	}
	var settled value.Map
	var visible []any
	missing := map[int]bool{}
	disposedID := 0
	for _, op := range ops {
		prior := value.Obj(value.Obj(op["request"])["approved"])
		if prior["feedback_proof"] == nil || prior["kind"] != approved["kind"] || prior["replaces"] != nil {
			continue
		}
		source, current := value.Obj(prior["source"]), value.Obj(approved["source"])
		if source["kind"] != current["kind"] || !value.Equal(source["id"], current["id"]) {
			continue
		}
		if !value.Equal(source, current) {
			return nil, errors.New("feedback source attribution changed")
		}
		if op["status"] == "pending" {
			return nil, errors.New("reconcile pending feedback reply first")
		}
		if op["status"] != "verified" {
			continue
		}
		if !value.Equal(prior["parent"], approved["parent"]) {
			return nil, errors.New("feedback routing parent changed")
		}
		path := value.String(op["operation"])
		if lastReplyDecision(op) != nil {
			recovery, err := j.ReviewRecovery(ctx, path, "reconcile-reply", nil)
			if err != nil {
				return nil, err
			}
			d := value.Obj(recovery["disposition"])
			if !value.Equal(prior["feedback_proof"], approved["feedback_proof"]) || prior["body"] != approved["body"] {
				return nil, errors.New("reply disposition belongs to a different assessment, reassess before publication")
			}
			if settled != nil {
				return nil, errors.New("ambiguous managed reply dispositions")
			}
			disposedID = value.Int(value.Obj(op["receipt"])["id"])
			settled = value.Map{"operation": path, "status": "reconciled", "decision": d["decision"], "disposition_id": d["disposition_id"], "replacement_operation": d["replacement_operation"]}
			continue
		}
		if visible == nil {
			visible, err = (GitHubPublisher{API: j.ReviewAPI}).replies(ctx, approved)
			if err != nil {
				return nil, err
			}
		}
		present := false
		for _, raw := range visible {
			row := value.Obj(raw)
			if value.Equal(row["id"], value.Obj(op["receipt"])["id"]) && row["body"] == prior["body"] && matchesPublicationActor(prior, value.Obj(row["user"])) {
				present = true
				break
			}
		}
		if !present {
			missing[value.Int(value.Obj(op["receipt"])["id"])] = true
		}
	}
	// Metadata refresh can bind more than one historical proof to a single send.
	if disposedID > 0 {
		delete(missing, disposedID)
	}
	if len(missing) > 0 {
		return nil, errors.New("verified feedback reply changed or is unavailable, inspect and dispose the original operation before continuing")
	}
	return settled, nil
}
