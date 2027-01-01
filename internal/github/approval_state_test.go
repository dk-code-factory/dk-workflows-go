package github

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func TestApprovalState(t *testing.T) {
	t.Parallel()
	p := Pull{AuthorID: 1, Head: "head", URL: "pr", Base: "base", BaseTip: "target"}
	review := func(id, actor int, state, head, at string) value.Map {
		return value.Map{"id": id, "user": value.Map{"id": actor, "login": "Owner"}, "state": state, "commit_id": head, "submitted_at": "2026-02-04T00:00:" + at + "Z"}
	}
	approval := review(1, 2, "APPROVED", "head", "01")
	thread := value.Map{"id": "thread", "isOutdated": true, "isResolved": true}
	d := value.Map{"head": "head", "pr": "pr", "base": "base", "target": "target", "reviews": []any{approval, review(2, 1, "APPROVED", "head", "02"), review(3, 4, "APPROVED", "old", "03")}, "threads": []any{thread}}
	read := func() ApprovalState {
		s, err := ReviewState(p, d)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := read()
	if !s.Clear() || len(s.Approved) != 1 || s.Approved[2] != "owner" {
		t.Fatal(s)
	}
	approval["body"] = "edited"
	if read().Digest == s.Digest {
		t.Fatal("ignored edit")
	}
	approval["state"] = "DISMISSED"
	if len(read().Approved) != 0 {
		t.Fatal("dismissed approval")
	}
	approval["state"] = "APPROVED"
	thread["isResolved"] = false
	if read().Clear() {
		t.Fatal("outdated thread unresolved")
	}
	thread["isResolved"] = true
	d["reviews"] = []any{review(4, 2, "CHANGES_REQUESTED", "head", "04"), approval, review(5, 2, "COMMENTED", "head", "05")}
	if read().Clear() || len(read().Approved) != 0 {
		t.Fatal("stale approval despite requested changes")
	}
	p.Head = "next"
	if _, err := ReviewState(p, d); err == nil {
		t.Fatal("stale discussion")
	}
}
