package feedback

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/github"
	"github.com/dk-code-factory/dk-workflows-go/internal/publication"
	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestFollowupPlan(t *testing.T) {
	t.Parallel()
	for mode, want := range map[string]string{"pending reviewer inline": "eligible", "pending reviewer post": "recover_required", "unblocked post": "review_candidate", "equivalent pending": "recover_required", "moved": "eligible", "fallback": "review_candidate", "review": "review_candidate", "resolved": "excluded", "uncertain": "excluded", "unverified": "error", "unknown": "uncertain_age", "covered": "covered_request", "current": "recent_request", "current op": "recent_request", "pending": "recover_required", "prepared": "recover_required", "missing op": "error", "not applied": "error", "stale": "error", "spoof": "error", "identity": "error", "permissions": "publication_blocked", "thread blocked": "covered_request", "location": "location_required", "coverage": "coverage_required", "foreign": "error", "latest unknown": "covered_request", "superseded": "eligible", "incomplete": "error", "duplicate": "error"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			head, old, pr := strings.Repeat("a", 40), strings.Repeat("b", 40), "https://github.com/o/r/pull/1"
			i := Inspection{Head: head, PR: pr, History: github.ReviewHistory{Commits: []string{old, head}, NewCommits: map[string]int{old: 1, head: 0}}}
			source := github.FindingSource{Reference: "review", Kind: "review", URL: pr + "#pullrequestreview-1", ID: 1, Resolved: mode == "resolved"}
			if mode == "foreign" {
				source.URL = pr + "0#issuecomment-2"
			}
			i.Sources = map[string]github.FindingSource{"review": source, "comment": {Reference: "comment", Kind: "inline_comment", Thread: "thread", ID: 3, Parent: 2, URL: pr + "#discussion_r3", Outdated: true}}
			i.Resolutions = map[string]map[string]github.FindingResolution{"review": {"first": {Status: "resolved", Anchor: old}, "second": {Status: "unknown"}}, "comment": {"comment": {Status: "resolved", Anchor: old}}}
			first := value.Map{"reference": "review", "findingId": "first"}
			coverage := value.Map{"openThreads": []any{}, "currentRequests": []any{}, "evidence": "checked every reply"}
			f := value.Map{"key": "A", "source": "review", "disposition": "confirmed", "evidence": "reproduced", "requests": []any{first}, "latestRequest": "review", "coverage": coverage, "correction": "fix bounds", "location": value.Map{"path": "a.go", "line": 1, "side": "RIGHT"}}
			switch mode {
			case "pending reviewer inline", "pending reviewer post", "unblocked post", "equivalent pending":
				i.Operations = []Operation{{Path: "reviewer", Kind: "request-review", Status: "pending", InlineUnblocked: true, ReviewUnblocked: mode == "unblocked post" || mode == "equivalent pending"}}
				if mode == "pending reviewer inline" {
					f["requests"] = []any{first, value.Map{"reference": "comment"}}
				}
				if mode == "equivalent pending" {
					f["operations"] = []any{"reviewer"}
				}
			case "uncertain":
				f["disposition"] = "uncertain"
			case "unverified":
				delete(f, "evidence")
			case "moved", "thread blocked", "latest unknown", "superseded":
				f["requests"] = []any{first, value.Map{"reference": "comment"}}
				if mode == "latest unknown" || mode == "superseded" {
					first["findingId"] = "second"
				}
				if mode == "superseded" {
					f["latestRequest"] = "comment"
				}
			case "fallback", "unknown", "covered":
				first["findingId"] = "second"
				if mode == "unknown" {
					delete(f, "coverage")
				}
				if mode == "covered" {
					coverage["currentRequests"] = []any{"review"}
				}
			case "current":
				i.Resolutions["review"]["first"] = github.FindingResolution{Status: "resolved", Anchor: head}
			case "current op", "prepared", "pending", "not applied", "missing op":
				status := map[string]string{"current op": "verified", "prepared": "prepared", "pending": "pending", "not applied": "not_applied"}[mode]
				if status != "" {
					i.Operations = []Operation{{Path: "op", Status: status, Head: head}}
				}
				if mode != "pending" {
					f["operations"] = []any{"op"}
					f["latestRequest"] = "op"
				}
			case "spoof":
				first["anchor"] = old
			case "identity":
				delete(first, "findingId")
			case "location":
				value.Obj(f["location"])["side"] = "LEFT"
			case "coverage":
				delete(f, "coverage")
			case "incomplete":
				delete(coverage, "openThreads")
			}
			input := value.Map{"context": value.MustDigest(i), "head": head, "findings": []any{f}}
			if mode == "duplicate" {
				input["findings"] = []any{f, f}
			}
			if mode == "stale" {
				i.Discussion = "changed"
			}
			report, err := i.Plan(input, mode != "thread blocked", mode != "permissions")
			if want == "error" {
				if err == nil {
					t.Fatal(report)
				}
				return
			}
			if err != nil || report["publicationAuthority"] != false {
				t.Fatal(report, err)
			}
			out := value.Obj(value.List(report["findings"])[0])
			if out["status"] != want {
				t.Fatal(out)
			}
			if want == "eligible" {
				req := value.Obj(out["request"])
				if req["parent"] != 2 || value.Obj(req["source"])["thread_id"] != "thread" || !strings.Contains(value.String(req["body"]), source.URL) || out["newCommits"] != 1 {
					t.Fatal(out)
				}
			}
			if mode == "fallback" && (out["unknownAgeFallback"] != true || out["newCommits"] != nil) {
				t.Fatal(out)
			}
		})
	}
}

type readAPI func(string) (any, error)

func (fn readAPI) Call(_ context.Context, method, path string, _ value.Map) (any, error) {
	if method != "GET" {
		return nil, fmt.Errorf("unexpected mutation")
	}
	return fn(path)
}

func TestFollowupInspection(t *testing.T) {
	t.Parallel()
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	p := github.Pull{Host: "github.com", Repository: "o/r", Number: 2, URL: "https://github.com/o/r/pull/2", Head: head, Base: base, BaseTip: base, BaseRef: "main"}
	api := readAPI(func(path string) (any, error) {
		switch path {
		case "repos/o/r/pulls/2":
			return value.Map{"html_url": p.URL, "number": 2, "user": value.Map{"id": 1}, "commits": 1, "base": value.Map{"sha": base, "ref": "main", "repo": value.Map{"full_name": "o/r"}}, "head": value.Map{"sha": head}}, nil
		case "repos/o/r/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": base}}, nil
		case "repos/o/r/pulls/2/commits?per_page=100&page=1":
			return []any{value.Map{"sha": head, "parents": []any{value.Map{"sha": base}}}}, nil
		}
		return nil, fmt.Errorf("unexpected path %s", path)
	})
	discussion := value.Map{"pr": p.URL, "head": head, "base": base, "target": base, "comments": []any{value.Map{"id": 9, "body": "private content"}}}
	journal := publication.Journal{Root: t.TempDir()}
	_, err := journal.Prepare(t.Context(), "post-review", p.URL, value.Map{}, value.Map{"head": head, "body": "private content"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := Inspect(t.Context(), api, p, "", discussion, journal)
	if err != nil || len(result.Operations) != 1 || result.Operations[0].Status != "prepared" {
		t.Fatal(result, err)
	}
	full, summary := result.Report(true), result.Report(false)
	if full["context"] != summary["context"] || summary["publicationAuthority"] != false || strings.Contains(fmt.Sprint(summary), "private content") || value.Obj(summary["commitEvidence"])["commits"] != nil || len(value.List(value.Obj(full["commitEvidence"])["commits"])) != 1 {
		t.Fatal(summary, full)
	}
	if err := result.CheckJournal(t.Context(), journal); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.Prepare(t.Context(), "reply-inline", p.URL, value.Map{}, value.Map{"head": head}); err != nil {
		t.Fatal(err)
	}
	if err := result.CheckJournal(t.Context(), journal); err == nil {
		t.Fatal("missed new publication intent")
	}
	discussion["head"] = base
	if _, err := Inspect(t.Context(), api, p, "", discussion, journal); err == nil {
		t.Fatal("accepted stale discussion")
	}
}

func TestInlineCoverage(t *testing.T) {
	t.Parallel()
	a := value.Map{"id": 1, "node_id": "a", "body": "original", "html_url": "url"}
	b := value.Map{"id": 2, "node_id": "b", "body": "reply", "html_url": "url2", "in_reply_to_id": 1}
	first := value.Map{"id": "a", "databaseId": 1, "body": "original", "url": "url"}
	second := value.Map{"id": "b", "databaseId": 2, "body": "reply", "url": "url2", "replyTo": value.Map{"id": "a"}}
	d := value.Map{"inline_comments": []any{a, b}, "threads": []any{value.Map{"comments": []any{first, second}, "isOutdated": true}}}
	if err := checkInlineCoverage(d); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []value.Map{{"in_reply_to_id": 3}, {"body": "edited"}, {"node_id": "c"}, {"html_url": "elsewhere"}} {
		d["inline_comments"] = []any{a, value.Merge(b, edit)}
		if err := checkInlineCoverage(d); err == nil {
			t.Fatal(edit)
		}
	}
	d["inline_comments"] = []any{a, b}
	d["threads"] = []any{}
	if err := checkInlineCoverage(d); err == nil {
		t.Fatal("accepted missing thread")
	}
}

func TestFollowupLinkedCommits(t *testing.T) {
	t.Parallel()
	a, b, c := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	body := "https://github.com/o/r/commit/" + b + ". [link](https://github.com/o/r/pull/2/commits/" + a + "#file) https://github.com/o/r/commit/" + b + " https://example.com/o/r/commit/" + c
	findings, err := github.ReviewAnchors(t.Context(), nil, github.Pull{Host: "github.com"}, value.Map{"comments": []any{value.Map{"id": 1, "body": body}}})
	if err != nil {
		t.Fatal(err)
	}
	ref := "issuecomment-1"
	if !value.Equal(findings.Sources[ref].LinkedCommits, []string{a, b}) || findings.Resolutions[ref][ref].Status != "unknown" {
		t.Fatal(findings)
	}
	i := Inspection{ReviewFindings: findings, Head: c, History: github.ReviewHistory{Commits: []string{a, b, c}, NewCommits: map[string]int{a: 2, b: 1, c: 0}}}
	summary := i.Report(false)
	if !value.Equal(value.Obj(summary["commitEvidence"])["newCommits"], value.Map{a: 2, b: 1}) || summary["context"] != i.Report(true)["context"] {
		t.Fatal(summary)
	}
	input := value.Map{"head": c, "context": summary["context"], "findings": []any{value.Map{"key": "one", "source": ref, "disposition": "confirmed", "evidence": "verified", "requests": []any{value.Map{"reference": ref}}, "latestRequest": ref}}}
	out, err := i.Plan(input, true, true)
	if err != nil || value.Obj(value.List(out["findings"])[0])["status"] != "uncertain_age" {
		t.Fatal(out, err)
	}
}
