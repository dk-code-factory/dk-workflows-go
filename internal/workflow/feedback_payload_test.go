package workflow

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFeedbackPayloadBoundToVerifiedSource(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		change    value.Map
		wantError bool
	}{
		{"original", nil, false},
		{"parent", value.Map{"parent": 999}, true},
		{"path", value.Map{"path": "other.go"}, true},
		{"body", value.Map{"body": "Unverified answer"}, true},
		{"kind", value.Map{"kind": "reply-comment"}, true},
		{"source", value.Map{"feedback_identity": "thread:OTHER"}, true},
		{"thread", value.Map{"kind": "resolve-thread", "thread": "OTHER"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pr := "https://github.com/o/r/pull/1"
			item := value.Map{"source_id": 301, "body": "Check bounds", "url": pr + "#discussion_r301", "author": value.Map{"login": "reviewer"}, "id": "thread:TH1", "kind": "reply-inline", "parent": 301, "path": "parser.go", "thread": "TH1"}
			original := value.Map{"inputs": value.Map{"feedback_item": item, "feedback_policy": value.Map{"resolve_thread": true}}}
			report := feedbackReport("thread:TH1", "answered")
			report["answer"] = "> Check bounds\n\nFixed."
			source, _, err := renderFeedbackReply(pr, item, value.String(report["answer"]))
			if err != nil {
				t.Fatal(err)
			}
			approved := value.Map{"pr": pr, "source": source, "kind": "reply-inline", "parent": 301, "path": "parser.go", "feedback_identity": "thread:TH1", "body": report["answer"]}
			if err := feedbackPayloadMatches(value.Merge(approved, test.change), original, report); (err != nil) != test.wantError {
				t.Fatal(err, test.wantError)
			}
		})
	}
}
