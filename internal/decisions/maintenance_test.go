package decisions

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

type apiFunc func(context.Context, string, string, value.Map) (any, error)

func (f apiFunc) Call(c context.Context, m, p string, b value.Map) (any, error) { return f(c, m, p, b) }

type investigatorFunc func(context.Context, string, value.Map) (value.Map, error)

func (f investigatorFunc) Investigate(c context.Context, p string, m value.Map) (value.Map, error) {
	return f(c, p, m)
}
func maintenanceFixture(t *testing.T) (apiFunc, value.Map, value.Map, func()) {
	t.Helper()
	url := "https://github.com/owner/repo/pull/1"
	pull := value.Map{"number": 1, "html_url": url, "title": "routing", "body": "explicit rationale", "state": "open", "user": value.Map{"id": 42}, "head": value.Map{"sha": "head", "ref": "topic", "repo": value.Map{"full_name": "owner/repo"}}, "base": value.Map{"sha": "base", "ref": "main", "repo": value.Map{"full_name": "owner/repo"}}, "updated_at": "2026-12-10T12:00:00Z"}
	comment := value.Map{"id": 101, "body": "Keep replica zero as leader", "html_url": url + "#issuecomment-101", "user": value.Map{"id": 42}, "author_association": "MEMBER", "created_at": "2026-12-10T12:00:00Z", "updated_at": "2026-12-10T12:00:00Z"}
	deleted := false
	api := apiFunc(func(ctx context.Context, method, path string, body value.Map) (any, error) {
		switch {
		case path == "graphql":
			return value.Map{"data": value.Map{"repository": value.Map{"pullRequest": value.Map{"url": url, "headRefOid": "head", "reviewThreads": value.Map{"nodes": []any{}, "pageInfo": value.Map{"hasNextPage": false}}}}}}, nil
		case strings.HasPrefix(path, "repos/owner/repo/pulls?state=all"):
			return []any{pull}, nil
		case path == "repos/owner/repo/pulls/1":
			return pull, nil
		case path == "repos/owner/repo/git/ref/heads/main":
			return value.Map{"object": value.Map{"sha": "target"}}, nil
		case strings.HasPrefix(path, "repos/owner/repo/issues/1/comments?"):
			return []any{comment}, nil
		case strings.Contains(path, "/reviews?") || strings.HasPrefix(path, "repos/owner/repo/pulls/1/comments?"):
			return []any{}, nil
		case path == "repos/owner/repo/issues/comments/101":
			if deleted {
				return nil, errors.New("deleted source")
			}
			return comment, nil
		}
		t.Fatalf("unexpected fixture API %s %s", method, path)
		return nil, nil
	})
	return api, pull, comment, func() { deleted = true }
}

func TestMaintenanceOverlayPromotionDiscussionEditsAndCoverageGap(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	api, pull, comment, deleteComment := maintenanceFixture(t)
	url := value.String(pull["html_url"])
	calls := 0
	worker := investigatorFunc(func(_ context.Context, phase string, _ value.Map) (value.Map, error) {
		if phase != "maintenance" {
			t.Fatal(phase)
		}
		calls++
		return value.Map{"candidates": []Decision{decision("proposal", scoped("src/net"))}}, nil
	})
	r := Controller{Store: s, Worker: worker, Budget: 10}
	c, e := r.Maintain(context.Background(), api)
	if e != nil {
		t.Fatal(e)
	}
	if len(c.Decisions) != 1 || c.Coverage.Complete || c.Maintenance["discussion_coverage_gap"] == "" {
		t.Fatal(c)
	}
	var id, source string
	for k, h := range c.Decisions {
		id = k
		if h[0].OverlayPR != url {
			t.Fatal("unmerged choice escaped overlay")
		}
	}
	for k, v := range c.Sources {
		if v.Endpoint == "repos/owner/repo/issues/comments/101" {
			source = k
		}
	}
	if source == "" {
		t.Fatal("missing individual comment provenance")
	}
	if _, e = r.Maintain(context.Background(), api); e != nil || calls != 1 {
		t.Fatal("repeated caught-up PR", calls, e)
	}
	pull["state"] = "closed"
	pull["merged_at"] = "2026-12-11T12:00:00Z"
	pull["merge_commit_sha"] = "merge-sha"
	c, e = r.Maintain(context.Background(), api)
	if e != nil {
		t.Fatal(e)
	}
	h := c.Decisions[id]
	d := h[len(h)-1]
	if d.OverlayPR != "" || d.MergeCommit != "merge-sha" || d.Scope.Clauses[0].Branches[0] != "main" {
		t.Fatal("overlay not promoted with branch applicability", d)
	}
	for _, old := range h[:len(h)-1] {
		if old.OverlayPR == url && len(old.Scope.Clauses[0].Branches) != 0 {
			t.Fatal("overlay promotion changed historical scope", old)
		}
	}
	preMergeIndex := h[0].Sources[0]
	if !contains(d.HistoricalSources, preMergeIndex) || contains(d.Sources, preMergeIndex) || len(d.Sources) == 0 {
		t.Fatal("promoted choice must retain the old index only as history", d)
	}
	collector := Evidence{Store: s, API: api}
	if e = collector.Revalidate(context.Background(), d.Sources); e != nil {
		t.Fatal("merged proof no longer validates", e)
	}
	// A comment edit without any new commit or PR updated_at is still detected
	// when directly consumed. The old immutable proof is retained.
	_, e = s.Update(context.Background(), "", func(c *Catalog) error {
		h := c.Decisions[id]
		d := h[len(h)-1]
		d.Revision++
		d.Sources = append(d.Sources, source)
		c.Decisions[id] = append(h, d)
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if e = collector.Revalidate(context.Background(), []string{source}); e != nil {
		t.Fatal(e)
	}
	oldIndex, e := collector.Pull(context.Background(), 1)
	if e != nil {
		t.Fatal(e)
	}
	comment["body"] = "edited statement"
	if e = collector.Revalidate(context.Background(), []string{source}); e == nil {
		t.Fatal("edited old comment accepted")
	}
	c, _ = s.Read("")
	if !c.Sources[source].Stale {
		t.Fatal("changed source did not become stale")
	}
	fresh, e := collector.Pull(context.Background(), 1)
	if e != nil {
		t.Fatal(e)
	}
	if fresh["source"] == "" {
		t.Fatal(fresh)
	}
	if e = collector.Revalidate(context.Background(), []string{value.String(fresh["source"]), value.String(oldIndex["source"])}); e == nil {
		t.Fatal("older consumed conversation index accepted after current index")
	}
	c, _ = s.Read("")
	if !c.Sources[value.String(oldIndex["source"])].Stale {
		t.Fatal("older conversation index did not become stale")
	}
	for k, v := range c.Sources {
		if v.Endpoint == "repos/owner/repo/issues/comments/101" && !v.Stale {
			source = k
		}
	}
	deleteComment()
	if e = collector.Revalidate(context.Background(), []string{source}); e == nil {
		t.Fatal("deleted source accepted")
	}
}

func TestMaintenanceReplayPreservesIndependentCandidatesAndAnswers(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	api, pull, _, _ := maintenanceFixture(t)
	one := decision("one", scoped("src"))
	two := decision("two", scoped("docs"))
	first := Question{Text: "Which behavior?", Proofs: []string{"one"}}
	second := Question{Text: first.Text, Proofs: []string{"two"}}
	calls := 0
	r := Controller{Store: s, Worker: investigatorFunc(func(context.Context, string, value.Map) (value.Map, error) {
		calls++
		return value.Map{"candidates": []Decision{one, one, two, two}, "questions": []any{first, first, second, second}}, nil
	})}
	c, err := r.Maintain(t.Context(), api)
	if err != nil || len(c.Decisions) != 2 || len(c.Coverage.Questions) != 2 {
		t.Fatal("lost distinct scopes or proof sets", c, err)
	}
	for _, q := range c.Coverage.Questions {
		answer := "Use " + q.Proofs[0]
		src := proof(t, s, q.Proofs[0], "user", answer)
		if _, err := s.ResolveQuestion(t.Context(), q.ID, answer, src.ID, scoped("src")); err != nil {
			t.Fatal(err)
		}
	}
	before, err := s.Update(t.Context(), "", func(c *Catalog) error {
		for id, history := range c.Decisions {
			d := history[0]
			if d.OverlayPR != "" {
				d.Revision++
				d.Status = "retired"
				c.Decisions[id] = append(history, d)
				c.Coverage.Candidates[id] = "rejected"
			}
		}
		c.Coverage.Complete = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.PR = value.String(pull["html_url"])
	after, err := r.Maintain(t.Context(), api)
	if err != nil || calls != 2 || !value.Equal(after.Decisions, before.Decisions) || !value.Equal(after.Coverage, before.Coverage) || after.Maintenance["overlay-pr-1"] == "" {
		t.Fatal("replayed report changed retained answers, candidates or coverage", after.Coverage, calls, err)
	}
}
