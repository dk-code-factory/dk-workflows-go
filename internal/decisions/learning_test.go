package decisions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dk-code-factory/dk-workflows-go/internal/value"
)

func TestConnectedIncludesPotentialScopeOverlaps(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		a, b Clause
		want bool
	}{
		{"repository-wide", Clause{RepositoryWide: true}, Clause{Paths: []Selector{{"file", "src/a.go"}}}, true},
		{"glob-file", Clause{Paths: []Selector{{"glob", "src/**/*.go"}}}, Clause{Paths: []Selector{{"file", "src/net/a.go"}}}, true},
		{"glob-directory", Clause{Paths: []Selector{{"glob", "src/**/*.go"}}}, Clause{Paths: []Selector{{"directory", "src/net"}}}, true},
		{"glob-glob", Clause{Paths: []Selector{{"glob", "src/**/*.go"}}}, Clause{Paths: []Selector{{"glob", "src/net/*"}}}, true},
		{"conditions", Clause{Conditions: []string{"routing"}}, Clause{Conditions: []string{"routing"}}, true},
		{"area-and-path", Clause{Areas: []AreaRef{{"routing", 1}}}, Clause{Paths: []Selector{{"file", "src/a.go"}}}, true},
		{"unrelated-paths", Clause{Paths: []Selector{{"directory", "src/net"}}}, Clause{Paths: []Selector{{"file", "src/network/a.go"}}}, false},
		{"unrelated-files", Clause{Paths: []Selector{{"file", "src/a.go"}}}, Clause{Paths: []Selector{{"file", "src/a.go/other"}}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a := decision("a", Scope{Statement: "first", Clauses: []Clause{tt.a}})
			b := decision("b", Scope{Statement: "second", Clauses: []Clause{tt.b}})
			c := Catalog{Decisions: map[string][]Decision{"a": {a}, "b": {b}}}
			if got := len(connected(c, b)) > 0; got != tt.want {
				t.Fatalf("connected=%v, want %v", got, tt.want)
			}
			if got := len(connected(c, a)) > 0; got != tt.want {
				t.Fatalf("reverse connected=%v, want %v", got, tt.want)
			}
		})
	}
}

func TestConditionalConstraintsSurviveRetrieval(t *testing.T) {
	t.Parallel()
	s, _ := fixture(t)
	proof(t, s, "proof", "maintainer", "Do not cache routing results")
	d := decision("routing", Scope{Statement: "routing requests", Clauses: []Clause{{Conditions: []string{"routing"}}}})
	put(t, s, d)
	for _, tt := range []struct {
		name string
		q    Query
		want string
	}{
		{"evaluated", Query{Paths: []string{"src/net/a.go"}, Conditions: map[string]bool{"routing": true}}, "applicable"},
		{"unevaluated", Query{Paths: []string{"src/net/a.go"}}, "uncertain"},
		{"false", Query{Paths: []string{"src/net/a.go"}, Conditions: map[string]bool{"routing": false}}, "excluded"},
		{"unrelated-text", Query{Query: "cleanup unrelated memory"}, "uncertain"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := s.Search(tt.q)
			if err != nil {
				t.Fatal(err)
			}
			ms := got["matches"].([]Match)
			if len(ms) != 1 || ms[0].Applicability != tt.want {
				t.Fatal(got)
			}
			resolved, err := s.Resolve(tt.q)
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if tt.want == "excluded" {
				want = 0
			}
			if resolved["count"] != want {
				t.Fatal(resolved)
			}
		})
	}
}

func TestUserResolutionInvalidatesOnGoverningEvidenceChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := fixture(t)
	dir := t.TempDir()
	git(t, dir, "init")
	git(t, dir, "config", "user.name", "Fixture")
	git(t, dir, "config", "user.email", "fixture@example.test")
	if err := os.WriteFile(filepath.Join(dir, "source.go"), []byte("source behavior"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-m", "source")
	r := Controller{Store: s, Directory: dir, Budget: 100}
	if _, err := r.Inventory(ctx, "HEAD"); err != nil {
		t.Fatal(err)
	}
	proof(t, s, "proof", "maintainer", "old governing rationale")
	d := decision("d", scoped("src"))
	d.Status, d.Conflicts = "conflicting", []string{"q"}
	put(t, s, d)
	if _, err := s.Update(ctx, "", func(c *Catalog) error {
		c.Coverage.Questions = []Question{{ID: "q", Kind: "contradiction", Text: "Choose based on old rationale", Decisions: []string{"d"}, Proofs: []string{"proof"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	answer := "Use the exception based on that rationale"
	proof(t, s, "answer", "user", answer)
	if _, err := s.ResolveQuestion(ctx, "q", answer, "answer", scoped("src")); err != nil {
		t.Fatal(err)
	}
	assertBlocked := func(want bool) {
		t.Helper()
		got, err := s.Resolve(Query{Paths: []string{"src/a.go"}})
		if err != nil || got["blocked"] != want {
			t.Fatal(got, err)
		}
	}
	assertBlocked(false)
	// Unrelated generations and fresh verification receipts do not invalidate an answer.
	proof(t, s, "unrelated", "comment", "unrelated discussion")
	if _, err := s.Update(ctx, "", func(c *Catalog) error {
		h := c.Decisions["d"]
		d := h[len(h)-1]
		d.Revision++
		d.VerifiedAt, d.Verification = now(), "new-receipt"
		c.Decisions[d.ID] = append(h, d)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertBlocked(false)
	newer := proof(t, s, "proof", "maintainer", "changed governing rationale")
	quote := "unverified rationale"
	r.Worker = investigatorFunc(func(_ context.Context, phase string, input value.Map) (value.Map, error) {
		switch phase {
		case "plan-areas":
			return value.Map{"areas": []Area{}}, nil
		case "discover":
			return value.Map{"candidates": []Decision{}}, nil
		case "origins":
			return value.Map{"sources": []any{newer.ID}}, nil
		case "verify":
			if !value.Equal(input["stale_supporting_sources"], []string{"proof"}) {
				t.Fatalf("wrong stale supporting sources: %v", input["stale_supporting_sources"])
			}
			return value.Map{"supported": true, "explanation": "current code still supports this constraint", "execution_evidence": "fresh", "replaced_sources": []any{"proof"}, "authority_source": newer.ID, "authority_quote": quote}, nil
		case "reconcile":
			return value.Map{"questions": []any{}}, nil
		default:
			t.Fatal(phase)
			return nil, nil
		}
	})
	blocked, err := r.Bootstrap(ctx, "HEAD")
	if err == nil || !strings.Contains(err.Error(), "authoritative quotation is absent") {
		t.Fatal("eligible stale proof bypassed the authority check", err)
	}
	history := blocked.Decisions[d.ID]
	if latest := history[len(history)-1]; len(latest.HistoricalSources) != 0 || !contains(latest.Sources, "proof") || latest.Status == "confirmed" {
		t.Fatal("invalid authority changed the decision or its proof history", latest)
	}
	quote = "changed governing rationale"
	c, err := r.Bootstrap(ctx, "HEAD")
	if err != nil || !c.Coverage.Complete {
		t.Fatal(c.Coverage, err)
	}
	history = c.Decisions[d.ID]
	if latest := history[len(history)-1]; !value.Equal(latest.HistoricalSources, []string{"proof"}) ||
		!value.Equal(latest.Sources, []string{newer.ID}) || latest.Status != "confirmed" || c.Assessments[latest.Verification].AuthorityQuote != quote {
		t.Fatal("exact independent authority did not replace the stale proof", latest)
	}
	assertBlocked(true)
	// Old resolution stays available as stale history, not an effective answer.
	got, err := s.Search(Query{Paths: []string{"src/a.go"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range got["matches"].([]Match) {
		if m.ID == resolutionID("q") && m.Status != "stale" {
			t.Fatal(m)
		}
	}
	if _, err := s.ResolveQuestion(ctx, "q", answer, "answer", scoped("src")); err != nil {
		t.Fatal(err)
	}
	assertBlocked(false)
	c, _ = s.Read("")
	h := c.Decisions[resolutionID("q")]
	if len(h) != 2 || h[0].Verification == h[1].Verification {
		t.Fatal("renewal overwrote history", h)
	}
	// Missing bindings in older state are retained, but cannot settle conflicts.
	if _, err := s.Update(ctx, "", func(c *Catalog) error { c.Coverage.Questions[0].Governing = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	assertBlocked(true)
}
