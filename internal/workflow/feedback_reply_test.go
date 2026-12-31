package workflow

import (
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFeedbackReplyAttribution(t *testing.T) {
	t.Parallel()
	pr := "https://github.com/o/r/pull/9"
	pairs := "> first\n\nFixed.\n\n> second\n>\n> last\n\nTested."
	body := "first\nsecond\n\nlast"
	author := value.Map{"login": "reviewer"}
	for _, row := range []struct{ ref, fragment, kind string }{{"comments:3", "issuecomment-3", "issue_comment"}, {"reviews:3", "pullrequestreview-3", "review"}} {
		url := pr + "#" + row.fragment
		item := value.Map{"id": row.ref, "source_id": 3, "author": author, "kind": "reply-comment", "url": url, "body": body}
		source, got, err := renderFeedbackReply(pr, item, pairs)
		if err != nil || got != "Reply to [comment]("+url+") from @reviewer:\n\n"+pairs || source["kind"] != row.kind {
			t.Fatal(source, got, err)
		}
		for _, bad := range []string{"plain", "> unrelated\n\nFixed.", "> first\n\n", "Reply to [comment](x) from @me:\n\n" + pairs, pairs + "\n\n> absent\n\nWrong."} {
			if _, _, err := renderFeedbackReply(pr, item, bad); err == nil {
				t.Fatal(bad)
			}
		}
		for _, change := range []value.Map{{"author": nil}, {"url": url + "0"}, {"source_id": 4}, {"author": value.Map{"login": "bad\nhandle"}}} {
			if _, _, err := renderFeedbackReply(pr, value.Merge(item, change), pairs); err == nil {
				t.Fatal(change)
			}
		}
	}
	root := value.Map{"databaseId": 2, "body": "root", "author": author, "url": pr + "#discussion_r2"}
	later := value.Map{"databaseId": 3, "body": body, "author": author, "url": pr + "#discussion_r3"}
	thread := value.Map{"id": "TH", "comments": []any{root, later}, "isOutdated": true}
	items, err := feedbackItems(value.Map{"threads": []any{thread}}, nil)
	if err != nil || len(items) != 2 || items[1]["parent"] != 2 || items[1]["source_id"] != 3 || items[1]["id"] != "thread:TH:comment:3" {
		t.Fatal(items, err)
	}
	source, got, err := renderFeedbackReply(pr, items[1], pairs)
	if err != nil || got != pairs || source["id"] != 3 || source["url"] != later["url"] || source["thread_id"] != "TH" {
		t.Fatal(source, got, err)
	}
}
