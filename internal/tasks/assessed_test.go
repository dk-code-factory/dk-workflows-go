package tasks

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func TestAssessedIdentity(t *testing.T) {
	t.Parallel()
	s, _, _ := testStore(t)
	for _, owner := range []string{reviewOwner, fixOwner} {
		snapshot, err := s.AssessedStages(owner)
		if err != nil || snapshot["owner"] != owner || len(value.Obj(snapshot["stages"])) != 0 {
			t.Fatal(snapshot, err)
		}
		id, provider, err := AssessedIdentity(owner, "assessment", "")
		if err != nil || Key(s.Subject, id, provider, nil) != Key(s.Subject, "pr-purpose-assessment", "dk-workflows:dk-pr-assessment", nil) {
			t.Fatal(id, provider, err)
		}
		for _, decision := range []string{"", "_bad", "bad/choice", "bad:choice"} {
			if _, _, err := AssessedIdentity(owner, "comparison", decision); err == nil {
				t.Fatal(decision)
			}
		}
		if _, _, err := AssessedIdentity(owner, "alignment", "extra"); err == nil {
			t.Fatal("unscoped stage took a decision")
		}
		id, _, err = AssessedIdentity(owner, "comparison", "api.v2")
		if err != nil || owner == reviewOwner && id != "pr-architectural-api.v2-comparison" || owner == fixOwner && id != "issue-implementation-api.v2-comparison" {
			t.Fatal(id, err)
		}
	}
}
