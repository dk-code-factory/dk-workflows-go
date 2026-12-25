package decisions

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestRevalidateChecksEveryConsumedEndpointVersion(t *testing.T) {
	t.Parallel()
	for _, currentFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "current-first", false: "older-first"}[currentFirst], func(t *testing.T) {
			t.Parallel()
			s, _ := fixture(t)
			ctx := context.Background()
			endpoint := "repos/owner/repo/issues/comments/101"
			latest := value.Map{"body": "current rationale"}
			oldBytes, _ := value.Canonical(value.Map{"body": "older rationale"})
			newBytes, _ := value.Canonical(latest)
			old, err := s.Capture(ctx, Source{ID: "old", Kind: "comment", Endpoint: endpoint, Author: "github:42", CheckedAt: now()}, oldBytes)
			if err != nil {
				t.Fatal(err)
			}
			current, err := s.Capture(ctx, Source{ID: "current", Kind: "comment", Endpoint: endpoint, Author: "github:42", CheckedAt: now()}, newBytes)
			if err != nil {
				t.Fatal(err)
			}
			d := decision("d", scoped("src"))
			d.Sources = []string{old.ID}
			put(t, s, d)
			calls := 0
			api := apiFunc(func(_ context.Context, method, path string, _ value.Map) (any, error) {
				if method != "GET" || path != endpoint {
					t.Fatalf("unexpected request %s %s", method, path)
				}
				calls++
				return latest, nil
			})
			ids := []string{current.ID, old.ID}
			if !currentFirst {
				ids[0], ids[1] = ids[1], ids[0]
			}
			if err = (Evidence{Store: s, API: api}).Revalidate(ctx, ids); err == nil {
				t.Fatal("obsolete consumed source accepted")
			}
			c, err := s.Read("")
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 || !c.Sources[old.ID].Stale || c.Sources[current.ID].Stale || c.Coverage.Candidates[d.ID] != "origins" {
				t.Fatal("every consumed version must be checked using one fetch", calls, c)
			}
		})
	}
}

func TestBootstrapCompletionPreservesConcurrentInvalidation(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	ctx := context.Background()
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	git(t, dir, "commit", "--allow-empty", "-m", "empty source")
	r := Controller{Store: s, Directory: dir, Budget: 100}
	if _, err := r.Inventory(ctx, "HEAD"); err != nil {
		t.Fatal(err)
	}
	proof(t, s, "proof", "user", "retained explicit rationale")
	d := decision("d", scoped("src"))
	put(t, s, d)
	if _, err := s.Update(ctx, "", func(c *Catalog) error {
		c.Coverage.Candidates[d.ID] = "accepted"
		c.Coverage.Questions = []Question{{ID: "boundary", Kind: "boundary", Text: "Inspect the boundary"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := &fixtureInvestigator{calls: map[string]int{}}
	r.Worker = investigatorFunc(func(ctx context.Context, phase string, input value.Map) (value.Map, error) {
		if phase == "boundary" {
			// Revalidation can reopen a candidate after its loop has finished.
			_, err := s.Update(ctx, "", func(c *Catalog) error {
				c.Coverage.Candidates[d.ID] = "origins"
				c.Coverage.Complete = false
				return nil
			})
			return value.Map{"settled": true, "explanation": "boundary inspected"}, err
		}
		return w.Investigate(ctx, phase, input)
	})
	c, err := r.Bootstrap(ctx, "HEAD")
	if err == nil || c.Coverage.Complete {
		t.Fatal("pending investigation marked complete", c.Coverage, err)
	}
	c, err = r.Bootstrap(ctx, "HEAD")
	if err != nil || !c.Coverage.Complete || w.calls["origins"] != 1 || w.calls["verify"] != 1 {
		t.Fatal("same-commit resume skipped invalidated candidate", c.Coverage, w.calls, err)
	}
}

func TestFindStatementsPreservesUnicodeOriginalOffsets(t *testing.T) {
	t.Parallel()
	for _, letter := range []string{"Ⱥ", "K", "中"} {
		for name, suffix := range map[string]string{"end-of-statement": "", "long-suffix": strings.Repeat("中", 200)} {
			t.Run(letter+"/"+name, func(t *testing.T) {
				t.Parallel()
				s, _ := fixture(t)
				text := strings.Repeat(letter, 200) + " target rationale " + suffix
				// Retain the exact JSON statement format captured from GitHub.
				body, _ := value.Canonical(value.Map{"body": text})
				_, err := s.Capture(context.Background(), Source{ID: "unicode", Kind: "comment", URL: "https://github.com/owner/repo/pull/1#issuecomment-1", Author: "github:42", CheckedAt: now()}, body)
				if err != nil {
					t.Fatal(err)
				}
				result, err := (Evidence{Store: s}).FindStatements(context.Background(), 1, "target", 0)
				if err != nil {
					t.Fatal(err)
				}
				matches := result["matches"].([]value.Map)
				if len(matches) != 1 {
					t.Fatal(result)
				}
				snippet := value.String(matches[0]["snippet"])
				offset := matches[0]["statement_offset"].(int)
				if !utf8.ValidString(snippet) || !strings.Contains(snippet, "target") || !strings.HasPrefix(text[offset:], snippet) {
					t.Fatal("snippet no longer addresses original bytes", offset, snippet)
				}
			})
		}
	}
}

func TestBlobRequiresPinnedInventoryAndProof(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	e := Evidence{Store: s, Directory: t.TempDir()}
	if _, err := e.Blob(t.Context(), "src.go", 0); err == nil || !strings.Contains(err.Error(), "not pinned") {
		t.Fatal("attempted unpinned blob read", err)
	}
	src := proof(t, s, "legacy", "code", "staged data")
	if err := e.Revalidate(t.Context(), []string{src.ID}); err == nil || !strings.Contains(err.Error(), "not pinned") {
		t.Fatal("attempted to revalidate an unpinned code proof", err)
	}
}

func TestFindStatementsLocatesSynonymInOriginalText(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	text := "paxoslike " + strings.Repeat("K", 300) + " LINEARIZABLE reads."
	_, err := s.Capture(t.Context(), Source{ID: "late", Kind: "comment", URL: "https://github.com/owner/repo/pull/1", Author: "github:42", CheckedAt: now()}, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	result, err := (Evidence{Store: s}).FindStatements(t.Context(), 1, "Paxos", 0)
	if err != nil {
		t.Fatal(err)
	}
	matches := result["matches"].([]value.Map)
	if len(matches) != 1 || !strings.Contains(value.String(matches[0]["snippet"]), "LINEARIZABLE") || !strings.HasPrefix(text[value.Int(matches[0]["statement_offset"]):], value.String(matches[0]["snippet"])) {
		t.Fatal("snippet missed the matched token or original offset", matches)
	}
}

func TestEvidenceAndAreaChangesPreserveRetiredDecision(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "maintainer", "first")
	a := Area{ID: "routing", Revision: 1, Name: "Routing", Description: "Request routing", Includes: []string{"Paxos"}, ConfusedWith: []string{"Raft"}}
	if _, err := s.PutArea(t.Context(), "", a); err != nil {
		t.Fatal(err)
	}
	d := decision("retired", Scope{Statement: "Routing", Clauses: []Clause{{Areas: []AreaRef{{a.ID, 1}}}}})
	d.Status = "retired"
	put(t, s, d)
	if _, err := s.Update(t.Context(), "", func(c *Catalog) error {
		c.Coverage.Complete = true
		c.Coverage.Candidates[d.ID] = "rejected"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	proof(t, s, "proof", "maintainer", "changed")
	a.Revision++
	c, err := s.PutArea(t.Context(), "", a)
	if err != nil || len(c.Decisions[d.ID]) != 1 || c.Coverage.Candidates[d.ID] != "rejected" || !c.Coverage.Complete {
		t.Fatal("retired decision reopened", c.Coverage, err)
	}
}

func emptyController(t *testing.T) Controller {
	t.Helper()
	s, _ := fixture(t)
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "-c", "user.email=fixture@example.test", "-c", "user.name=Fixture", "commit", "--allow-empty", "-m", "fixture")
	r := Controller{Store: s, Directory: dir}
	if _, err := r.Inventory(t.Context(), "HEAD"); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBootstrapPreservesAnswersDuringInvestigation(t *testing.T) {
	t.Parallel()
	r := emptyController(t)
	const answer = "Retain the existing scope."
	proof(t, r.Store, "answer", "user", answer)
	if _, err := r.Store.Update(t.Context(), "", func(c *Catalog) error {
		c.Coverage.Questions = []Question{
			{ID: "active", Kind: "boundary", Text: "Which scope?"},
			{ID: "next", Kind: "intent", Text: "Which intent?", Rounds: 3},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.Worker = investigatorFunc(func(ctx context.Context, phase string, input value.Map) (value.Map, error) {
		if phase != "boundary" || input["question"].(Question).ID != "active" {
			t.Fatal(phase, input)
		}
		for _, id := range []string{"active", "next"} {
			if _, err := r.Store.ResolveQuestion(ctx, id, answer, "answer", scoped("src")); err != nil {
				t.Fatal(err)
			}
		}
		return value.Map{"settled": true, "explanation": "model answer"}, nil
	})
	c, err := r.Bootstrap(t.Context(), "HEAD")
	if err != nil || !c.Coverage.Complete {
		t.Fatal(c.Coverage, err)
	}
	for _, q := range c.Coverage.Questions {
		if q.Disposition != "user_resolved" || q.Answer != answer || !resolutionCurrent(c, q) {
			t.Fatal("user answer was overwritten", q)
		}
	}
}

func TestReopenedDecisionRetainsOneDriftQuestion(t *testing.T) {
	t.Parallel()
	r := emptyController(t)
	proof(t, r.Store, "proof", "maintainer", "Keep the behavior")
	d := decision("d", scoped("src"))
	put(t, r.Store, d)
	r.Worker = investigatorFunc(func(_ context.Context, phase string, _ value.Map) (value.Map, error) {
		switch phase {
		case "origins", "reconcile":
			return value.Map{}, nil
		case "verify":
			return value.Map{"supported": true, "execution_evidence": "initial", "explanation": "checked", "authority_source": "proof", "authority_quote": "Keep the behavior"}, nil
		default:
			t.Fatal(phase)
			return nil, nil
		}
	})
	if _, err := r.Bootstrap(t.Context(), "HEAD"); err != nil {
		t.Fatal(err)
	}
	r.Worker = investigatorFunc(func(_ context.Context, phase string, _ value.Map) (value.Map, error) {
		if phase == "boundary" {
			return value.Map{"settled": false}, nil
		}
		return value.Map{"supported": false, "execution_evidence": "drift", "explanation": "missing behavior"}, nil
	})
	for range 2 {
		if _, err := r.Store.Update(t.Context(), "", func(c *Catalog) error {
			c.Coverage.Complete = false
			c.Coverage.Candidates[d.ID] = "verify"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		c, err := r.Bootstrap(t.Context(), "HEAD")
		if err == nil || !strings.Contains(err.Error(), "unresolved decision question") || len(c.Coverage.Questions) != 1 {
			t.Fatal(c.Coverage, err)
		}
		h := c.Decisions[d.ID]
		if !value.Equal(h[len(h)-1].Conflicts, []string{c.Coverage.Questions[0].ID}) {
			t.Fatal("duplicated conflict link", h)
		}
	}
}

func TestOnlyCurrentRepositoryReplacementSettlesContradiction(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"current", "overlay", "mismatched", "stale"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			r := emptyController(t)
			s := r.Store
			const quote = "Replace this selection"
			proof(t, s, "proof", "maintainer", quote)
			proof(t, s, "support", "comment", "Context")
			proof(t, s, "old", "comment", "Old context")
			proof(t, s, "old", "comment", "Updated context")
			a, b := decision("first", scoped("src")), decision("second", scoped("src"))
			a.Status, a.Conflicts = "conflicting", []string{"q"}
			put(t, s, a)
			b.Supersedes = []string{a.ID}
			b.SupersessionSource, b.SupersessionQuote = "proof", quote
			b.Status, b.Verification, b.VerifiedAt = "confirmed", "assessment", now()
			b.Sources = append(b.Sources, "support")
			b.HistoricalSources = []string{"old"}
			if state == "overlay" {
				b.OverlayPR = "https://github.com/owner/repo/pull/2"
			}
			if _, err := s.Update(t.Context(), "", func(c *Catalog) error {
				c.Assessments[b.Verification] = Assessment{Decision: b.ID, Subject: AssessmentSubject(b), Supported: true, AuthoritySource: "proof", AuthorityQuote: quote, Execution: "verified", Explanation: "replace"}
				c.Coverage.Candidates[a.ID] = "accepted"
				c.Coverage.Questions = []Question{{ID: "q", Kind: "contradiction", Text: "Which choice?", Decisions: []string{a.ID}, Rounds: 3}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			put(t, s, b)
			if _, err := s.Update(t.Context(), "", func(c *Catalog) error {
				if state == "stale" {
					src := c.Sources["support"]
					src.Stale = true
					c.Sources[src.ID] = src
				}
				if state == "mismatched" {
					delete(c.Assessments, b.Verification)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if state == "current" {
				_, active, err := s.PolicyEvidence(b.ID)
				if err != nil || active["old"] != nil || active["proof"] == nil || active["support"] == nil {
					t.Fatal("historical proof interfered with current policy", active, err)
				}
			}
			if state == "stale" {
				if _, _, err := s.PolicyEvidence(b.ID); err == nil {
					t.Fatal("stale active proof admitted")
				}
			}
			out, err := s.Resolve(Query{Paths: []string{"src/file.go"}})
			if err != nil {
				t.Fatal(err)
			}
			first := value.Obj(value.List(out["commitments"])[0])
			if (first["historical_decision"] == a.ID) != (state == "current") {
				t.Fatal("wrong active commitment", first)
			}
			r.Worker = &fixtureInvestigator{calls: map[string]int{}}
			before, err := s.Read("")
			if err != nil {
				t.Fatal(err)
			}
			c, err := r.Bootstrap(t.Context(), "HEAD")
			q := c.Coverage.Questions[0]
			if state == "current" {
				if err != nil || q.Disposition != "sourced_revision" {
					t.Fatal("current replacement did not settle", q, err)
				}
				// With no paths the identical scopes are uncertain. The
				// settled contradiction must not ask for a second answer.
				selection, err := s.Resolve(Query{})
				if err != nil || selection["blocked"] != false || selection["count"] != 2 || value.Obj(value.List(selection["commitments"])[0])["applicability"] != "uncertain" {
					t.Fatal("settled conflict blocked an uncertain task", selection, err)
				}
				proof(t, s, "support", "comment", "Changed support")
				selection, err = s.Resolve(Query{})
				if err != nil || selection["blocked"] != true {
					t.Fatal("stale resolver still settled the conflict", selection, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "unresolved decision question") || q.Disposition != "" {
				t.Fatal("invalid global settlement", q, err)
			} else if c.Generation != before.Generation {
				t.Fatal("retry changed the catalog without resolving a question")
			}
		})
	}
}

func TestReverificationPreservesOpenConflict(t *testing.T) {
	t.Parallel()
	r := emptyController(t)
	proof(t, r.Store, "proof", "maintainer", "Keep routing")
	proof(t, r.Store, "extra", "comment", "Additional evidence")
	d := decision("d", scoped("src"))
	put(t, r.Store, d)
	verifies := 0
	r.Worker = investigatorFunc(func(_ context.Context, phase string, input value.Map) (value.Map, error) {
		switch phase {
		case "origins", "boundary":
			return value.Map{}, nil
		case "verify":
			verifies++
			if verifies == 2 && input["decision"].(Decision).Status != "conflicting" {
				t.Fatal("reconcile cleared the contradiction", input)
			}
			return value.Map{"supported": true, "execution_evidence": strings.Repeat("v", verifies), "explanation": "checked", "authority_source": "proof", "authority_quote": "Keep routing"}, nil
		case "reconcile":
			if verifies == 1 {
				return value.Map{"sources": []any{"extra"}, "questions": []any{Question{Kind: "contradiction", Text: "Which routing?"}}}, nil
			}
			return value.Map{}, nil
		default:
			t.Fatal(phase)
			return nil, nil
		}
	})
	c, err := r.Bootstrap(t.Context(), "HEAD")
	h := c.Decisions[d.ID]
	if err == nil || !strings.Contains(err.Error(), "unresolved decision question") || verifies != 2 || h[len(h)-1].Status != "conflicting" {
		t.Fatal("verify cleared the contradiction", h, err)
	}
	if _, _, err := r.Store.PolicyEvidence(d.ID); err == nil {
		t.Fatal("unresolved contradiction used for policy")
	}
}
