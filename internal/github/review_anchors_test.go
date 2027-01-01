package github

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

const findingKey = "11111111-2222-3333-4444-555555555555"
const reportTitle = "Code Review by Qodo\n"
const reportBlock = "<details><summary>1. Check bounds <code>🐞 Bug</code></summary>\nhttps://app.qodo.ai/findings/" + findingKey + "\nUse `x + y`</details>\n"

func TestFindingMarkup(t *testing.T) {
	t.Parallel()
	for _, sample := range []string{"`x  y`", "<pre>x  y</pre>", "\n    x  y", "\n~~~\nx  y\n~~~", "\n````\nx  y\n````", "<code>x  y</code>", "'x  y'"} {
		if canonicalFinding(sample) == canonicalFinding(strings.ReplaceAll(sample, "  ", " ")) {
			t.Errorf("lost code in %q", sample)
		}
	}
	if canonicalFinding("Check **bounds**") != canonicalFinding("Check  bounds") {
		t.Error("formatting changed request")
	}
	for _, bad := range []string{reportBlock + reportBlock, strings.TrimSuffix(reportBlock, "</details>\n"), "<!--" + reportBlock + "-->", "<blockquote>" + reportBlock + "</blockquote>", "```\n" + reportBlock + "```", "<pre>" + reportBlock + "</pre>", strings.ReplaceAll(reportBlock, "</summary>", ""), strings.ReplaceAll(reportBlock, "<details>", "<details/>")} {
		if ids, ok := qodoFindings(reportTitle + bad); ok || len(ids) != 1 {
			t.Errorf("uncertain markup %q: %v %v", bad, ids, ok)
		}
	}
}

func TestFindingIntroduction(t *testing.T) {
	t.Parallel()
	p := Pull{Host: "github.com", Repository: "o/r"}
	sha := strings.Repeat("a", 40)
	footer := "<!-- https://github.com/o/r/commit/" + sha + " -->"
	created := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	s := FindingSource{Reference: "issuecomment-1", ID: 1, Kind: "issue_comment", CreatedAt: created.Format(time.RFC3339)}
	push := func(id string, n int) value.Map {
		return value.Map{"afterCommit": value.Map{"oid": sha}, "id": id, "createdAt": created.Add(time.Duration(n) * time.Minute).Format(time.RFC3339)}
	}
	pushes := []value.Map{push("first", 1), push("latest", 2), push("future", 4)}
	original := reportTitle + reportBlock + footer
	current := reportTitle + strings.ReplaceAll(strings.ReplaceAll(reportBlock, "1.", "2)"), "<code>🐞 Bug</code>", "") + "\n" + footer + "\n*Powered by [Qodo](https://www.qodo.ai/)*"
	for _, mode := range []string{"normal", "changed", "missing", "before push", "quoted", "wrong owner", "unclosed", "ambiguous", "no history", "late review", "wrong creation", "inside comment"} {
		first, last := original, current
		at := created.Add(3 * time.Minute)
		source := s
		switch mode {
		case "changed":
			first = strings.ReplaceAll(first, "x + y", "x  + y")
		case "before push":
			at = created.Add(time.Second)
		case "quoted":
			first = strings.ReplaceAll(first, footer, "> "+footer)
		case "wrong owner":
			first = strings.ReplaceAll(first, "/o/r/", "/o/b/")
		case "unclosed":
			first = strings.ReplaceAll(first, footer, "~~~\n"+footer)
		case "ambiguous":
			first = strings.ReplaceAll(footer, sha, strings.Repeat("b", 40)) + "\n" + first
		case "late review":
			source.Kind = "review"
			source.ReviewCommit = sha
		case "wrong creation":
			source.CreatedAt = ""
		case "inside comment":
			first = strings.ReplaceAll(first, footer, "<!-- outer\n"+footer)
		}
		chain := []reviewRevision{{"start", "pending", created}, {"introduced", first, at}}
		if mode == "missing" {
			chain = append(chain, reviewRevision{"removed", "pending", at.Add(time.Second)})
		}
		chain = append(chain, reviewRevision{"final", last, at.Add(time.Hour)})
		if mode == "no history" {
			chain = nil
		}
		r := resolveFindings(p, source, last, chain, pushes)["qodo:"+findingKey]
		if mode == "normal" {
			if r.Status != "resolved" || r.Revision != "introduced" || r.Anchor != sha || r.Push != "latest" || r.RequestedAt != at.Format(time.RFC3339) {
				t.Errorf("%s: %+v", mode, r)
			}
		} else if r.Status != "unknown" || r.Anchor != "" || r.Revision != "" {
			t.Errorf("%s: %+v", mode, r)
		}
	}
}

func TestReviewAnchors(t *testing.T) {
	t.Parallel()
	at := "2025-01-01T00:00:00Z"
	sha := strings.Repeat("c", 40)
	api := apiFunc(func(_ context.Context, method, path string, in value.Map) (any, error) {
		if method != "POST" || path != "graphql" || in["query"] != editsQuery {
			t.Fatal(in)
		}
		node := value.Map{"id": value.Obj(in["variables"])["id"], "body": "request", "createdAt": at, "includesCreatedEdit": false, "userContentEdits": value.Map{"totalCount": 0, "nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}
		return value.Map{"data": value.Map{"node": node}}, nil
	})
	inline := func(id string, n int) value.Map {
		return value.Map{"id": id, "databaseId": n, "body": "request", "createdAt": at, "pullRequestReview": value.Map{"id": "review", "databaseId": 1}}
	}
	thread := value.Map{"id": "thread", "isOutdated": true, "comments": []any{inline("root", 2), inline("reply", 3)}}
	discussion := value.Map{"reviews": []any{value.Map{"id": 1, "node_id": "review", "body": "request", "commit_id": sha}}, "threads": []any{thread}, "comments": []any{value.Map{"id": 4, "body": "https://github.com/o/r/commit/" + sha}}}
	result, err := ReviewAnchors(t.Context(), api, Pull{}, discussion)
	if err != nil || len(result.Sources) != 4 || !result.Sources["reply"].Outdated || result.Sources["reply"].Parent != 2 {
		t.Fatal(result, err)
	}
	for ref, want := range map[string]string{"root": sha, "reply": "", "pullrequestreview-1": sha, "issuecomment-4": ""} {
		if got := result.Resolutions[ref][ref]; got.Anchor != want || got.Source != ref {
			t.Error(got)
		}
	}
	discussion["threads"] = []any{thread, thread}
	if _, err := ReviewAnchors(t.Context(), api, Pull{}, discussion); err == nil {
		t.Error("accepted duplicate thread comments")
	}
}

func TestFindingCodeBoundaries(t *testing.T) {
	t.Parallel()
	for _, code := range []string{
		"\n````md\n```\n</details> x  y\n```\n````\n",
		"\n> ~~~~~\n> x  y </details>\n> ~~~~~\n",
		"inline ````x  y `` </details>````",
		"inline ``x  y ` </details>``",
		"<PRE title='>'>x  y </details></PRE>",
	} {
		body := reportTitle + strings.Replace(reportBlock, "`x + y`", code, 1)
		before, ok := qodoFindings(body)
		after, valid := qodoFindings(strings.Replace(body, "Check bounds", "Check   **bounds**", 1))
		changed, _ := qodoFindings(strings.Replace(body, "x  y", "x y", 1))
		key := "qodo:" + findingKey
		if !ok || !valid || before[key] == "" || before[key] != after[key] || changed[key] == before[key] {
			t.Errorf("incorrect code classification for %q", code)
		}
	}
	for _, bad := range []string{"\n````go\nx\n```\n", "\n~~~~\nx\n~~~~~\n", "inline ``x```", "</details bogus>", "<code>"} {
		if ids, ok := qodoFindings(reportTitle + reportBlock + bad); ok || len(ids) != 1 {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestFindingArrivalEvidence(t *testing.T) {
	t.Parallel()
	p := Pull{Host: "github.com", Repository: "o/r"}
	sha := strings.Repeat("f", 40)
	at := time.Now().UTC()
	event := value.Map{"afterCommit": value.Map{"oid": sha}, "id": "event", "createdAt": at.Format(time.RFC3339Nano)}
	footer := "<!-- https://github.com/o/r/commit/" + sha + " -->"
	for _, prefix := range []string{"````\n", "~~~\n", "<code>", "<blockquote>", "inline `\n"} {
		if got, _, _ := reportHead(p, reviewRevision{"rev", prefix + footer, at}, []value.Map{event}); got != "" {
			t.Error(prefix)
		}
	}
	r := reviewRevision{"rev", "````\n" + footer + "\n````\n" + footer, at}
	if got, _, _ := reportHead(p, r, []value.Map{event}); got != sha {
		t.Fatal(got)
	}
	if got, _, _ := reportHead(p, r, []value.Map{event, {"afterCommit": value.Map{"oid": sha}, "id": "unknown"}}); got != "" {
		t.Error("accepted ambiguous push history")
	}
}
