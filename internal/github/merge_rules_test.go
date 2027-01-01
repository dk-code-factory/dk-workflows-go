package github

import (
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"testing"
)

func TestLiveMergeRules(t *testing.T) {
	t.Parallel()
	status := value.Map{"protection": value.Map{"requiresApprovingReviews": true, "requiredApprovingReviewCount": 2, "requiresCodeOwnerReviews": false}}
	rule := value.Map{"type": "pull_request", "parameters": value.Map{"required_approving_review_count": 1, "require_code_owner_review": true, "allowed_merge_methods": []any{"squash"}}}
	count, owner, err := mergeRequirements(status, []any{rule}, "squash")
	if err != nil || count != 2 || !owner {
		t.Fatal(count, owner, err)
	}
	for _, blocked := range []value.Map{rule, {"type": "required_linear_history"}, {"type": "merge_queue"}, {"type": "update"}} {
		if _, _, err := mergeRequirements(status, []any{blocked}, "merge"); err == nil {
			t.Fatal(blocked)
		}
	}
	approved := map[int]string{7: "owner"}
	if !globalOwner("# approval\n* @Owner\n", approved) || globalOwner("* @owner\nsrc/ @different", approved) || globalOwner("* @different", approved) || globalOwner("* @org/team", approved) {
		t.Fatal("invalid live owner selection")
	}
}
