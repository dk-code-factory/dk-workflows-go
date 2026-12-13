package experiment

import (
	"context"
	"encoding/json"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
	"strings"
	"testing"
)

func TestEvidencePagesPreserveLongUnicodeAndRequireEveryPage(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("line 界🙂\n", 2500)
	pages, e := evidencePages(text)
	if e != nil || len(pages) < 2 || strings.Join(pages, "") != text {
		t.Fatal("pages damaged evidence", e)
	}
	reader := newEvidenceReader(map[string]any{"metadata": "metadata", "diff": text, "feedback": "feedback"})
	tool := reader.tool("experiment/0", nil)
	if reader.validate("experiment/0") == nil {
		t.Fatal("unread review accepted")
	}
	for _, kind := range []string{"metadata", "diff", "feedback"} {
		pages, _ := evidencePages(reader.data[kind])
		for page := range pages {
			args, _ := json.Marshal(value.Map{"kind": kind, "page": page})
			if _, e := tool.Execute(context.Background(), args); e != nil {
				t.Fatal(e)
			}
		}
	}
	if e := reader.validate("experiment/0"); e != nil {
		t.Fatal(e)
	}
	if reader.validate("another/0") == nil {
		t.Fatal("another worker inherited coverage")
	}
	if _, e := tool.Execute(context.Background(), json.RawMessage(`{"kind":"diff","page":999}`)); e == nil {
		t.Fatal("invalid page accepted")
	}
	if value.Obj(reader.coverage()["experiment/0"])["diff"] != len(pages) {
		t.Fatal(reader.coverage())
	}
}
func TestFeedbackProjectionRetainsBodiesAndThreadState(t *testing.T) {
	t.Parallel()
	c := value.Map{"comments": []any{value.Map{"body": "general"}}, "reviews": []any{value.Map{"body": "review", "state": "CHANGES_REQUESTED"}}, "threads": []any{value.Map{"id": "t", "isResolved": false, "isOutdated": true, "comments": []any{value.Map{"id": "x", "url": "url-x", "body": "thread-body"}}}}, "inline_comments": []any{value.Map{"html_url": "url-x", "body": "thread-body"}, value.Map{"html_url": "url-y", "body": "orphan-body"}}}
	p := FeedbackProjection(c)
	if len(value.List(p["orphan_inline"])) != 1 {
		t.Fatal(p)
	}
	b, _ := json.Marshal(p)
	for _, body := range []string{"general", "review", "thread-body", "orphan-body"} {
		if strings.Count(string(b), `"body":"`+body+`"`) != 1 {
			t.Fatal("lost or duplicated body", body, string(b))
		}
	}
	thread := value.Obj(value.List(p["threads"])[0])
	if thread["isResolved"] != false || thread["isOutdated"] != true {
		t.Fatal(thread)
	}
}
