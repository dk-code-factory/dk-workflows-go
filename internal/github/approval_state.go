package github

import (
	"errors"
	"strings"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

// ApprovalState uses numeric identities and exact commits. A later comment
// cannot revive a dismissed approval or silently clear a change request.
type ApprovalState struct {
	Approved   map[int]string
	Blocking   map[int]bool
	Unresolved []string
	Digest     string
}

func (s ApprovalState) Clear() bool { return len(s.Blocking) == 0 && len(s.Unresolved) == 0 }

func ReviewState(p Pull, discussion value.Map) (ApprovalState, error) {
	s := ApprovalState{Approved: map[int]string{}, Blocking: map[int]bool{}}
	if p.AuthorID <= 0 || p.Head == "" || discussion["head"] != p.Head || discussion["pr"] != p.URL || discussion["base"] != p.Base || discussion["target"] != p.BaseTip || value.List(discussion["reviews"]) == nil || value.List(discussion["threads"]) == nil {
		return s, errors.New("incomplete or stale review discussion")
	}
	seen := map[int]bool{}
	times := map[int]time.Time{}
	for _, raw := range value.List(discussion["reviews"]) {
		row := value.Obj(raw)
		id := value.Int(row["id"])
		if id <= 0 || !value.Equal(row["id"], id) || seen[id] {
			return s, errors.New("invalid or repeated review")
		}
		seen[id] = true
		switch row["state"] {
		case "PENDING", "COMMENTED":
			continue
		case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
		default:
			return s, errors.New("unknown review state")
		}
		user := value.Obj(row["user"])
		actor := value.Int(user["id"])
		at, err := time.Parse(time.RFC3339, value.String(row["submitted_at"]))
		if err != nil || actor <= 0 || !value.Equal(actor, user["id"]) || !value.Text(user["login"]) || !value.Text(row["commit_id"]) {
			return s, errors.New("incomplete reviewer identity or revision")
		}
		if prior, ok := times[actor]; ok {
			if at.Equal(prior) {
				return s, errors.New("ambiguous review chronology")
			}
			if at.Before(prior) {
				continue
			}
		}
		times[actor] = at
		delete(s.Approved, actor)
		delete(s.Blocking, actor)
		if row["state"] == "CHANGES_REQUESTED" {
			s.Blocking[actor] = true
		}
		if row["state"] == "APPROVED" && row["commit_id"] == p.Head && actor != p.AuthorID {
			s.Approved[actor] = strings.ToLower(value.String(user["login"]))
		}
	}
	threadIDs := map[string]bool{}
	for _, raw := range value.List(discussion["threads"]) {
		t := value.Obj(raw)
		id := value.String(t["id"])
		closed, ok := t["isResolved"].(bool)
		_, known := t["isOutdated"].(bool)
		if id == "" || threadIDs[id] || !ok || !known {
			return s, errors.New("invalid review thread")
		}
		threadIDs[id] = true
		if !closed {
			s.Unresolved = append(s.Unresolved, id)
		}
	}
	s.Digest = value.MustDigest(discussion)
	return s, nil
}
