package workflow

import (
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func decisionExample(pr string) (value.Map, value.Map) {
	const quote = "Keep the interface stable."
	c := value.Map{"comments": []any{value.Map{"id": 101, "html_url": pr + "#issuecomment-101", "body": quote, "user": value.Map{"login": "author", "id": 1}}}, "inline_comments": []any{}, "reviews": []any{}, "threads": []any{}}
	choice := value.Map{"choice": "Keep API.", "scope": "Client", "disposition": "settled", "sources": []any{value.Map{"source": "comments:101", "quote": quote}}}
	return c, value.Map{"heading": "Agreements", "entries": []any{choice}, "discussion": value.MustDigest(c), "rewrite": false}
}

func TestBoundedDecisionEdit(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"append", "nested", "rewrite", "new", "scope", "private", "url", "duplicate", "fence", "changed", "heading", "unsettled"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			const prior = "Intro\r\n\r\nAgreements\r\n----------\r\n"
			const suffix = "## Tests\r\nKeep this.\r\n"
			p := github.Pull{URL: "https://github.com/o/r/pull/1", Body: prior + "Existing\r\n" + suffix}
			c, e := decisionExample(p.URL)
			entry := value.Obj(value.List(e["entries"])[0])
			switch mode {
			case "nested":
				p.Body = prior + "### Older notes\r\nLegacy\r\n" + suffix
			case "rewrite":
				e["rewrite"] = true
			case "new":
				p.Body = suffix
			case "scope":
				entry["scope"] = "All\n## Tests"
			case "private":
				value.Obj(value.List(entry["sources"])[0])["source"] = "assignment"
			case "url":
				value.Obj(value.List(c["comments"])[0])["html_url"] = "https://example.org"
				e["discussion"] = value.MustDigest(c)
			case "duplicate":
				p.Body += "## Agreements\n"
			case "fence":
				p.Body += "~~~\n"
			case "changed":
				c["comments"] = []any{}
			case "heading":
				e["heading"] = "Other\n## Surprise"
			case "unsettled":
				entry["disposition"] = "paused"
			}
			raw, err := decisionEdit(p, c, e)
			if mode != "nested" && mode != "append" && mode != "rewrite" && mode != "new" {
				if err == nil {
					t.Fatal(raw)
				}
				return
			}
			fields := value.Obj(raw["fields"])
			body := value.String(fields["body"])
			if mode == "nested" && !strings.HasSuffix(body, "### Older notes\r\nLegacy\r\n"+suffix) {
				t.Fatal(body)
			}
			if err != nil || len(fields) != 1 || !strings.Contains(body, "- Keep API. (Client) [source]("+p.URL+"#issuecomment-101)\r\n") || strings.Contains(body, "Existing") != (mode == "append") || mode != "new" && (!strings.HasPrefix(body, prior) || !strings.HasSuffix(body, suffix)) || mode == "new" && !strings.HasPrefix(body, suffix+"\r\n\r\n## Agreements") {
				t.Fatal(err, body)
			}
		})
	}
}
