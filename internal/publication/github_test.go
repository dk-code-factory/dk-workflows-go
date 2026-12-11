package publication

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type gitHubAPI func(context.Context, string, string, value.Map) (any, error)

func (f gitHubAPI) Call(ctx context.Context, method, path string, body value.Map) (any, error) {
	return f(ctx, method, path, body)
}
func TestEditPublicationRechecksInputsAndNeverResends(t *testing.T) {
	const pr = "https://github.com/o/r/pull/1"
	head := strings.Repeat("a", 40)
	title, body := "before", "body"
	sends := 0
	allowed := true
	p := GitHubPublisher{Authorize: func(context.Context, string, value.Map) error {
		if !allowed {
			return errors.New("permission withdrawn")
		}
		return nil
	}, API: gitHubAPI(func(_ context.Context, method, path string, fields value.Map) (any, error) {
		if path != "repos/o/r/pulls/1" {
			t.Errorf("unexpected path %s", path)
		}
		if method == "PATCH" {
			sends++
			if v, ok := fields["title"]; ok {
				title = value.String(v)
			}
			if v, ok := fields["body"]; ok {
				body = value.String(v)
			}
		}
		return value.Map{"html_url": pr, "head": value.Map{"sha": head}, "title": title, "body": body}, nil
	})}
	expected, request, e := p.Prepare(context.Background(), value.Map{"kind": "edit-pr", "pr": pr, "head": head, "fields": value.Map{"title": "after"}})
	if e != nil {
		t.Fatal(e)
	}
	j := journal(t)
	prepared, e := j.Prepare(context.Background(), "edit-pr", pr, expected, request)
	if e != nil {
		t.Fatal(e)
	}
	path := value.String(prepared["operation"])
	if _, e = j.Execute(context.Background(), path, p, false); e != nil {
		t.Fatal(e)
	}
	if sends != 1 || title != "after" {
		t.Fatal(sends, title)
	}
	if _, e = j.Execute(context.Background(), path, p, true); e != nil {
		t.Fatal(e)
	}
	if sends != 1 {
		t.Fatal("resent verified edit")
	}
	allowed = false
	if _, e = j.Execute(context.Background(), path, p, true); e == nil {
		t.Fatal("old receipt granted future authorization")
	}
	retained, e := j.Load(path)
	if e != nil || retained["status"] != "verified" || retained["receipt"] == nil {
		t.Fatal(retained, e)
	}
}
func TestPreparedSiblingBlockedByUncertainSend(t *testing.T) {
	j := journal(t)
	ctx := context.Background()
	a, e := j.Prepare(ctx, "edit-pr", "target", value.Map{}, value.Map{"title": "first"})
	if e != nil {
		t.Fatal(e)
	}
	b, e := j.Prepare(ctx, "edit-pr", "target", value.Map{}, value.Map{"title": "second"})
	if e != nil {
		t.Fatal(e)
	}
	p := &publisher{ready: true, fail: true}
	if _, e = j.Execute(ctx, value.String(a["operation"]), p, false); e == nil {
		t.Fatal("lost uncertainty")
	}
	if _, e = j.Execute(ctx, value.String(b["operation"]), p, false); e == nil {
		t.Fatal("second mutation bypassed pending operation")
	}
	if p.sends != 1 {
		t.Fatal("dispatched sibling after uncertain send")
	}
}
